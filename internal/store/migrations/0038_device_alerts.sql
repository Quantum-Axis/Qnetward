-- Device alerts: tell someone when a network device stops answering, or when
-- an interface they chose to watch goes down. Interfaces are opt-in, since a
-- switch's desk ports go down every time a laptop is unplugged. They are kept
-- by name: SNMP indexes can change when a device restarts.
ALTER TABLE network_devices
	ADD COLUMN IF NOT EXISTS alert_unreachable BOOLEAN NOT NULL DEFAULT TRUE,
	ADD COLUMN IF NOT EXISTS alert_interfaces JSONB NOT NULL DEFAULT '[]',
	ADD COLUMN IF NOT EXISTS notify_email TEXT NOT NULL DEFAULT '',
	-- Polls missed in a row, so one lost packet isn't an outage.
	ADD COLUMN IF NOT EXISTS failed_polls INT NOT NULL DEFAULT 0;

-- A row exists while an alert is firing, so each problem alerts once and once
-- more when it clears. interface is empty for an unreachable device.
CREATE TABLE IF NOT EXISTS device_alert_states (
	device_id BIGINT NOT NULL REFERENCES network_devices(id) ON DELETE CASCADE,
	workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
	interface TEXT NOT NULL DEFAULT '',
	firing_since TIMESTAMPTZ NOT NULL DEFAULT NOW(),
	PRIMARY KEY (device_id, interface)
);

GRANT SELECT, INSERT, UPDATE, DELETE ON device_alert_states TO qnetward_tenant;

ALTER TABLE device_alert_states ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS workspace_isolation ON device_alert_states;
CREATE POLICY workspace_isolation ON device_alert_states
	TO qnetward_tenant
	USING (workspace_id = NULLIF(current_setting('app.workspace_id', true), '')::bigint)
	WITH CHECK (workspace_id = NULLIF(current_setting('app.workspace_id', true), '')::bigint);

-- Agents that only poll devices now alert when they go offline. Ones that are
-- long gone already count as reported, so this doesn't wake anyone for them.
UPDATE probe_agents a SET offline_since = a.last_seen_at
WHERE a.secret_hash IS NOT NULL AND a.offline_since IS NULL
	AND a.last_seen_at < NOW() - INTERVAL '10 minutes'
	AND EXISTS (SELECT 1 FROM network_devices d WHERE d.agent_id = a.id AND d.enabled);

-- Channels that hear about hosts also hear about network devices.
UPDATE notification_channels
SET events = array_append(events, 'devices')
WHERE 'hosts' = ANY(events) AND NOT ('devices' = ANY(events));
