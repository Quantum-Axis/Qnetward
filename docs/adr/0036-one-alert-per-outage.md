# 36. One failed device sends one alert

## Status

Accepted. Builds on [0034](0034-device-alerts.md) and [0035](0035-topology-from-lldp-and-cdp.md).

## Context

When a core switch fails, every device behind it stops answering too. Each used to send its own alert, which buries the one that matters.

## Decision

- A poll now only records that a device is unreachable. `topology.Outages` looks at all of a workspace's failed devices together and says which failed and which are behind one.
- We don't know where an agent sits in the network, and don't need to. A failed device next to one that still answers is where the trouble starts. Failed devices that only touch other failed ones are behind the nearest such device. When nothing connected still answers, the device that joins the most others is named.
- The decision is made right after the poll that confirmed the failure. It waits, for at most 3 minutes, only when a neighbor could still change the answer: one that has missed a single poll, or that hasn't been polled since the failure began. A 30-second pass picks up the ones that waited.
- Devices that go down later behind a failure already reported send nothing to channels. A device with its own `notify_email` still has that address told, about the end as well.
- When the failed device is back, the ones behind it get 3 minutes to answer. Any that don't are looked at again as failures of their own.
- `device_alert_states` keeps who was told and which device is in front (migration 0040). Rows are claimed with an update, so one server sends each alert.

## Consequences

- Grouping is only as good as the map. Devices without LLDP or CDP alert one by one, as before.
- A single device that fails beside working neighbors alerts as fast as before.
- A watched interface on a neighbor still sends its own "interface down" alert beside the outage.
