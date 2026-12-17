# 37. Alerts are confirmed, can be planned around, and can be taken

## Status

Accepted. Builds on [0010](0010-uptime-monitors-run-in-process.md) and [0034](0034-device-alerts.md).

## Context

One dropped packet marked a monitor down and woke people up. Planned work did the same. And once an alert was out, nobody could tell whether someone was on it, or quiet it for an hour.

## Decision

- **Confirm first.** A failed check is tried again after 5 seconds and once more after 10. Only when all three fail does it count. The result that passes or the last failure is stored once, with `attempts`. A monitor already known to be down isn't rechecked. Agents do the same on their side from 0.6.0.
- **Maintenance windows** cover some monitors, or the whole workspace including rules, hosts, devices, and agents. Checks keep running and are stored with `maintenance`, but send nothing and don't count towards uptime. `monitors.told_down` remembers whether people heard about a failure, so one that outlives the window alerts when it ends, and one nobody heard about sends no recovery.
- **Open alerts** aren't a table. `store.OpenAlerts` reads the state each kind of alert already keeps, and gives every one a key such as `monitor:12`. `alert_handling` holds only what people did with a key: who took it, and until when it's snoozed.
- Taking an alert tells the same channels, and stops an alert rule's reminders. It doesn't hide a recovery.
- A snooze holds back every message about its subject. When it ends, one message says whether the alert is still open or was resolved meanwhile.

## Consequences

- A real outage is reported about 15 seconds later, plus the time the extra tries take.
- Repeating windows are a fixed 24 hours or 7 days apart in UTC, so they move by an hour on the local clock when daylight saving changes.
- Agents before 0.6.0 still report a single failed check, and the server trusts it.
- If the snooze can't be read, the alert is sent.
