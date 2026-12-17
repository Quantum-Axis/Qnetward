package api

import (
	"fmt"
	"time"

	"qnetward/internal/platform/mailer"
	"qnetward/internal/store"
)

// sendDeviceAlerts tells the workspace's channels, and the device's own
// address, about alerts a poll started or cleared.
func (srv *Server) sendDeviceAlerts(change store.DeviceChange) {
	for _, c := range change.Alerts {
		in, event := deviceAlert(change.Device, c, srv.buildConfiguredDashboardURL("devices"))
		srv.notifyChannels(change.Device.WorkspaceID, store.ChannelEventDevices, toNotice(in, event))
		srv.emailAlert(in)
	}
}

func deviceAlert(d store.NetworkDevice, c store.DeviceAlertChange, dashboardURL string) (mailer.AlertEmailInput, string) {
	device := fmt.Sprintf("%s (%s)", d.Name, d.Address)
	since := c.Since.UTC().Format("15:04 UTC on 2 Jan")
	in := mailer.AlertEmailInput{To: d.NotifyEmail, Target: device, TriggeredAt: time.Now().UTC(), DashboardURL: dashboardURL}

	if c.Interface == "" {
		if c.Firing {
			in.Severity = "critical"
			in.Title = fmt.Sprintf("%s is unreachable", d.Name)
			in.Summary = fmt.Sprintf("%s stopped answering SNMP polls from the agent %s.", device, d.AgentName)
			if d.LastError != "" {
				in.Summary += " Last error: " + d.LastError
			}
			return in, "device.unreachable"
		}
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
