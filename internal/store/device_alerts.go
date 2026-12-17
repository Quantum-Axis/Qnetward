package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

// deviceDownPolls is how many polls in a row must fail before a device counts
// as unreachable. SNMP runs over UDP, so a single miss is often a lost packet.
const deviceDownPolls = 2

// maxAlertInterfaces caps the interfaces watched on one device.
const maxAlertInterfaces = 64

// DeviceAlertFiring is an alert that is firing on a device now. Interface is
// empty when the device itself is unreachable.
type DeviceAlertFiring struct {
	Interface   string    `json:"interface"`
	FiringSince time.Time `json:"firing_since"`
	// Behind names the failed device this one is reached through.
	Behind string `json:"behind,omitempty"`
}

// DeviceAlertChange is an alert that started or stopped firing.
type DeviceAlertChange struct {
	Interface string // empty for the device itself
	Alias     string
	Firing    bool
	// Disabled is set when an interface alert cleared because someone turned
	// the interface off on the device, not because it came back.
	Disabled bool
	Since    time.Time
	// For a device that is answering again: whether people were told about it
	// by itself, and the address that was told about it as part of another
	// device's outage.
	Reported  bool
	EmailedTo string
}

func validateDeviceAlerts(d *NetworkDevice) error {
	names := []string{}
	for _, n := range d.AlertInterfaces {
		n = clip(n, 120)
		if n != "" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	if len(names) > maxAlertInterfaces {
		return errors.New("watch at most 64 interfaces on one device")
	}
	d.AlertInterfaces = names
	d.NotifyEmail = strings.TrimSpace(d.NotifyEmail)
	if d.NotifyEmail != "" {
		email, err := NormalizeEmail(d.NotifyEmail)
		if err != nil {
			return err
		}
		d.NotifyEmail = email
	}
	return nil
}

// interfaceState is what a poll said about a watched interface. Some devices
// drop an interface from the list when its module is pulled, so a missing one
// is down too.
type interfaceState struct {
	down, disabled bool
	alias          string
}

func stateOfInterface(ifs []DeviceIf, name string) interfaceState {
	for _, f := range ifs {
		if f.Name == name {
			return interfaceState{down: f.Admin == "up" && f.Oper != "up", disabled: f.Admin == "down", alias: f.Alias}
		}
	}
	return interfaceState{down: true}
}

// deviceAlertChanges fires and clears a device's alerts for a poll. An
// unreachable device is only recorded here: whether it failed, or sits behind
// one that did, is decided by looking at all of them (ClaimOutage). It runs
// inside RecordDeviceSample's transaction, which holds the device's row, so
// each transition happens once however many servers are running.
func deviceAlertChanges(ctx context.Context, tx *sql.Tx, d NetworkDevice, failedPolls int, prev []DeviceIf, sm DeviceSample) ([]DeviceAlertChange, error) {
	firing := map[string]bool{}
	for _, a := range d.Alerts {
		firing[a.Interface] = true
	}
	var out []DeviceAlertChange
	fire := func(c DeviceAlertChange) error {
		c.Firing = true
		if err := tx.QueryRowContext(ctx, `INSERT INTO device_alert_states (device_id, workspace_id, interface, firing_since, notified_at)
			VALUES ($1, $2, $3, $4, CASE WHEN $3 = '' THEN NULL ELSE NOW() END) RETURNING firing_since`,
			d.ID, d.WorkspaceID, c.Interface, sm.At).Scan(&c.Since); err != nil {
			return err
		}
		out = append(out, c)
		return nil
	}
	resolve := func(c DeviceAlertChange) error {
		if err := tx.QueryRowContext(ctx, `DELETE FROM device_alert_states WHERE device_id = $1 AND interface = $2
				RETURNING firing_since, notified_at IS NOT NULL AND behind_device_id IS NULL, emailed_to`,
			d.ID, c.Interface).Scan(&c.Since, &c.Reported, &c.EmailedTo); err != nil {
			return err
		}
		out = append(out, c)
		return nil
	}

	if !sm.Reachable {
		if d.Enabled && d.AlertUnreachable && !firing[""] && failedPolls >= deviceDownPolls {
			return out, fire(DeviceAlertChange{})
		}
		return nil, nil
	}
	if firing[""] {
		if err := resolve(DeviceAlertChange{}); err != nil {
			return nil, err
		}
	}
	// An empty list means the interface walk failed, not that all are gone.
	if !d.Enabled || len(sm.Interfaces) == 0 {
		return out, nil
	}
	var quiet bool
	if len(d.AlertInterfaces) > 0 {
		if err := tx.QueryRowContext(ctx, `SELECT `+everythingInMaintenanceSQL("$1"), d.WorkspaceID).Scan(&quiet); err != nil {
			return nil, err
		}
	}
	for _, name := range d.AlertInterfaces {
		now := stateOfInterface(sm.Interfaces, name)
		switch {
		case firing[name] && !now.down:
			if err := resolve(DeviceAlertChange{Interface: name, Alias: now.alias, Disabled: now.disabled}); err != nil {
				return nil, err
			}
		// Two polls must agree, so a link that blips between them stays quiet.
		// During maintenance nothing fires; if it is still down after, it does.
		case !quiet && !firing[name] && now.down && len(prev) > 0 && stateOfInterface(prev, name).down:
			if err := fire(DeviceAlertChange{Interface: name, Alias: now.alias}); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}
