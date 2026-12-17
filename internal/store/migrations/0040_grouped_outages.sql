-- When a switch fails, everything behind it stops answering too. These say
-- which unreachable devices people have been told about, and which are only
-- down because another one is, so one failure sends one alert.
ALTER TABLE device_alert_states
	-- NULL until someone was told. Interface alerts are always sent at once.
	ADD COLUMN IF NOT EXISTS notified_at TIMESTAMPTZ,
	-- The failed device this one is reached through.
	ADD COLUMN IF NOT EXISTS behind_device_id BIGINT REFERENCES network_devices(id) ON DELETE SET NULL,
	-- Set when the device's own address was emailed about an outage that
	-- channels heard about as part of the one in front, so it hears the end too.
	ADD COLUMN IF NOT EXISTS emailed_to TEXT NOT NULL DEFAULT '',
	-- Don't decide before this: the device in front just came back.
	ADD COLUMN IF NOT EXISTS hold_until TIMESTAMPTZ NOT NULL DEFAULT NOW();

-- Everything firing now has already been sent.
UPDATE device_alert_states SET notified_at = firing_since WHERE notified_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_device_alert_states_pending ON device_alert_states (workspace_id) WHERE interface = '' AND notified_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_device_alert_states_behind ON device_alert_states (behind_device_id) WHERE behind_device_id IS NOT NULL;
