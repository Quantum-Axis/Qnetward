# 34. Device alerts come from the poll that sees the change

## Status

Accepted. Follows [0031](0031-network-devices-over-snmp.md).

## Context

Agents poll network devices, but nobody is told when one stops answering or an uplink drops. SNMP runs over UDP, so a single missed poll often means a lost packet, and most ports on an access switch go down whenever a laptop is unplugged.

## Decision

- Alerts are settings on the device (migration 0038), not separate rules: `alert_unreachable` (on by default), `alert_interfaces` (none by default, up to 64), and an optional `notify_email`.
- A device is unreachable after two failed polls in a row, counted in `failed_polls`. A watched interface is down when it is enabled but has no link, or has vanished from the list, in two successful polls in a row. An empty interface list is a failed walk and changes nothing.
- Transitions are decided inside `RecordDeviceSample`, which already locks the device's row, so each one is sent once across server instances. `device_alert_states` holds a row while an alert fires.
- Interfaces are remembered by name, because SNMP indexes can change on a restart.
- Recovery needs one good poll. If someone disables a watched interface on the device, its alert closes and says so. Switching an alert off, or pointing the device somewhere else, closes it without a message.
- Alerts go to channels subscribed to the new `devices` event (added to channels that had `hosts`) as `device.unreachable`, `device.recovered`, `interface.down`, and `interface.recovered`.

## Consequences

- Detection takes up to two poll intervals: one to two minutes at the default of 60 seconds.
- When an agent goes offline its devices aren't polled, so they raise nothing. The agent's offline alert covers that, and now also goes out for agents that only poll devices.
- A device behind an unreachable one alerts too. Grouping them needs topology, which comes next.
