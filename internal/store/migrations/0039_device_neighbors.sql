-- Who each network device is connected to, from LLDP or CDP, for the topology
-- map. NULL means its neighbors have never been read (an older agent, or no
-- poll yet); an empty list means the device reported none.
ALTER TABLE network_devices
	ADD COLUMN IF NOT EXISTS neighbors JSONB,
	ADD COLUMN IF NOT EXISTS neighbors_at TIMESTAMPTZ,
	-- The device's own LLDP identity, to recognize it in others' lists.
	ADD COLUMN IF NOT EXISTS chassis_id TEXT NOT NULL DEFAULT '';
