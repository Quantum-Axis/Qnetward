# 35. The topology map is built from LLDP and CDP

## Status

Accepted. Follows [0031](0031-network-devices-over-snmp.md).

## Context

People want to see how their network is cabled without drawing it. Most managed switches announce themselves to their neighbors over LLDP, and Cisco gear over CDP, and both tables can be read with the SNMP access we already have.

## Decision

- Agent 0.5.0 reads the LLDP tables, and on Cisco devices the CDP cache, with a scheduled poll every five minutes. Live mode skips them. A reading that fails sends nothing, so the last good one stays.
- The server keeps each device's own LLDP identity and its neighbor list on the device's row (migration 0039). A switch forgets a neighbor about two minutes after its link drops, so a neighbor last heard on an interface that is down now is kept for 7 days. That is how the map can show a broken link.
- `internal/topology` builds the graph on each request from the devices table. Nothing about the map is stored, so it can't drift from the devices.
- A neighbor is matched to a monitored device by chassis ID first. Addresses and names only match between devices polled by the same agent, because sites reuse both, and not at all when two devices fit. An unmatched neighbor becomes a "not monitored" node.
- Both ends of a cable usually describe it. They are merged into one link when their interfaces agree or one side can't be matched. A link is down if either monitored end is down.
- The console lays the map out itself as a tree from the busiest device. The links are also in a table, which serves keyboards and screen readers.

## Consequences

- Only devices with LLDP or CDP turned on show links, and only their direct neighbors. Unmanaged switches in between are invisible.
- A device polled by two names or through two agents can appear twice if it has no chassis ID.
- The graph makes it possible to group alerts behind a failed device ([0036](0036-one-alert-per-outage.md)).
