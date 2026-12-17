package api

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"qnetward/internal/platform/mailer"
	"qnetward/internal/store"
	"qnetward/internal/topology"
)

// outageRecheck is how long devices behind a failed one get to answer again
// once it is back, before they alert on their own. Tests shorten it.
var outageRecheck = 3 * time.Minute

// sendDeviceAlerts tells the workspace's channels, and the device's own
// address, about alerts a poll started or cleared. It reports whether a device
// became unreachable, which reportOutages has to look into.
func (srv *Server) sendDeviceAlerts(change store.DeviceChange) bool {
	unreachable := false
	for _, c := range change.Alerts {
		if c.Interface == "" && c.Firing {
			unreachable = true
			continue
		}
		key := fmt.Sprintf("device:%d", change.Device.ID)
		if c.Interface != "" {
			key = fmt.Sprintf("interface:%d:%s", change.Device.ID, c.Interface)
		}
		if srv.snoozed(change.Device.WorkspaceID, key) {
			continue
		}
		in, event := deviceAlert(change.Device, c, srv.buildConfiguredDashboardURL("devices"))
		if c.Interface == "" && !c.Reported {
			// Channels only heard about the device in front of this one.
			in.To = c.EmailedTo
			srv.emailAlert(in)
			continue
		}
		srv.notifyChannels(change.Device.WorkspaceID, store.ChannelEventDevices, toNotice(in, event))
		srv.emailAlert(in)
	}
	return unreachable
}

// watchOutages looks again at unreachable devices that were waiting for their
// neighbors to be polled.
func (srv *Server) watchOutages(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	workspaces, err := srv.store.PendingOutageWorkspaces(ctx, outageRecheck)
	if err != nil {
		log.Printf("checking for device outages failed: %v", err)
		return
	}
	for _, id := range workspaces {
		srv.reportOutages(ctx, id)
	}
}

// reportOutages sends one alert for each failure in a workspace, naming the
// device that failed and the ones that went down with it.
func (srv *Server) reportOutages(ctx context.Context, workspaceID int64) {
	// During planned maintenance they stay unreported, and watchOutages
	// returns to them when it is over.
	if quiet, err := srv.store.InMaintenance(ctx, workspaceID); err != nil || quiet {
		return
	}
	devices, states, err := srv.store.Outages(ctx, workspaceID)
	if err != nil {
		log.Printf("reading device outages for workspace %d failed: %v", workspaceID, err)
		return
	}
	sent := false
	for _, o := range topology.Outages(devices, states, time.Now()) {
		var ids []int64
		if o.RootNew {
			ids = append(ids, o.Root.ID)
		}
		for _, d := range o.Behind {
			ids = append(ids, d.ID)
		}
		claimed, err := srv.store.ClaimOutage(ctx, workspaceID, ids, o.Root.ID)
		if err != nil {
			log.Printf("claiming device outages for workspace %d failed: %v", workspaceID, err)
			continue
		}
		o.RootNew = claimed[o.Root.ID]
		o.Behind = slices.DeleteFunc(o.Behind, func(d store.NetworkDevice) bool { return !claimed[d.ID] })
		if !o.RootNew && len(o.Behind) == 0 {
			continue // another server sent it, or they answered just now
		}
		sent = true
		if srv.snoozed(workspaceID, fmt.Sprintf("device:%d", o.Root.ID)) {
			continue
		}
		in := outageAlert(o, srv.buildConfiguredDashboardURL("topology"))
		// Devices that join a failure already reported aren't news to channels.
		_, known := states[o.Root.ID]
		if o.RootNew || !known {
			srv.notifyChannels(workspaceID, store.ChannelEventDevices, toNotice(in, "device.unreachable"))
		}
		var emails []string
		if o.RootNew {
			emails = append(emails, o.Root.NotifyEmail)
		}
		for _, d := range o.Behind {
			// The root's own address already knows about a reported failure.
			if o.RootNew || !known || d.NotifyEmail != o.Root.NotifyEmail {
				emails = append(emails, d.NotifyEmail)
			}
		}
		slices.Sort(emails)
		for _, to := range slices.Compact(emails) {
			in.To = to
			srv.emailAlert(in)
		}
	}
	if sent {
		srv.events.publish(workspaceID, liveEvent{Type: EventDevice})
	}
}

func outageAlert(o topology.Outage, dashboardURL string) mailer.AlertEmailInput {
	label := func(d store.NetworkDevice) string { return fmt.Sprintf("%s (%s)", d.Name, d.Address) }
	const most = 10
	var names []string
	for _, d := range o.Behind {
		if len(names) == most {
			names = append(names, fmt.Sprintf("and %d more", len(o.Behind)-most))
			break
		}
		names = append(names, d.Name)
	}
	list := strings.Join(names, ", ")
	count := "1 device"
	if len(o.Behind) != 1 {
		count = fmt.Sprintf("%d devices", len(o.Behind))
	}

	in := mailer.AlertEmailInput{Severity: "critical", Target: label(o.Root), TriggeredAt: time.Now().UTC(), DashboardURL: dashboardURL}
	if !o.RootNew {
		in.Title = fmt.Sprintf("%s behind %s unreachable", count, o.Root.Name)
		in.Summary = fmt.Sprintf("%s isn't answering, and neither is what connects through it: %s.", label(o.Root), list)
		return in
	}
	in.Title = o.Root.Name + " is unreachable"
	in.Summary = fmt.Sprintf("%s stopped answering SNMP polls from the agent %s.", label(o.Root), o.Root.AgentName)
	if o.Root.LastError != "" {
		in.Summary += " Last error: " + strings.TrimRight(o.Root.LastError, ".") + "."
	}
	if len(o.Behind) > 0 {
		in.Title = fmt.Sprintf("%s is unreachable, with %s behind it", o.Root.Name, count)
		in.Summary += " Also down, and likely because of it: " + list + "."
	}
	return in
}

func deviceAlert(d store.NetworkDevice, c store.DeviceAlertChange, dashboardURL string) (mailer.AlertEmailInput, string) {
	device := fmt.Sprintf("%s (%s)", d.Name, d.Address)
	since := c.Since.UTC().Format("15:04 UTC on 2 Jan")
	in := mailer.AlertEmailInput{To: d.NotifyEmail, Target: device, TriggeredAt: time.Now().UTC(), DashboardURL: dashboardURL}

	if c.Interface == "" { // unreachable ones go through outageAlert
		in.Severity = "success"
		in.Title = fmt.Sprintf("%s is reachable again", d.Name)
		in.Summary = fmt.Sprintf("%s is answering again after being unreachable since %s.", device, since)
		return in, "device.recovered"
	}

	name := c.Interface
	if c.Alias != "" {
		name = fmt.Sprintf("%s (%s)", c.Interface, c.Alias)
	}
	in.Target = fmt.Sprintf("%s, %s", device, name)
	switch {
	case c.Firing:
		in.Severity = "warning"
		in.Title = fmt.Sprintf("%s: %s is down", d.Name, c.Interface)
		in.Summary = fmt.Sprintf("Interface %s on %s has lost its link.", name, device)
		return in, "interface.down"
	case c.Disabled:
		in.Severity = "info"
		in.Title = fmt.Sprintf("%s: %s was turned off", d.Name, c.Interface)
		in.Summary = fmt.Sprintf("Interface %s on %s is now disabled in the device's configuration, so its alert from %s is closed.", name, device, since)
	default:
		in.Severity = "success"
		in.Title = fmt.Sprintf("%s: %s is back up", d.Name, c.Interface)
		in.Summary = fmt.Sprintf("Interface %s on %s is up again after being down since %s.", name, device, since)
	}
	return in, "interface.recovered"
}
