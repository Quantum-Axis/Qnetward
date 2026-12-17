-- What an HTTP monitor sends and expects beyond a plain GET: method, body,
-- header names, and response checks. NULL is a plain GET.
ALTER TABLE monitors
	ADD COLUMN IF NOT EXISTS http_options JSONB,
	-- The header values, sealed, since that is where tokens go.
	ADD COLUMN IF NOT EXISTS http_headers TEXT NOT NULL DEFAULT '';

-- Heartbeat monitors wait for a job to call them instead of calling out.
-- interval_seconds is how often it should, grace_seconds how late it may be,
-- and next_run_at when it counts as missed.
ALTER TABLE monitors DROP CONSTRAINT IF EXISTS monitors_protocol_check;
ALTER TABLE monitors ADD CONSTRAINT monitors_protocol_check CHECK (protocol IN ('ping', 'tcpping', 'http', 'heartbeat'));
ALTER TABLE monitors
	ADD COLUMN IF NOT EXISTS grace_seconds INTEGER NOT NULL DEFAULT 0 CHECK (grace_seconds >= 0),
	ADD COLUMN IF NOT EXISTS heartbeat_token TEXT,
	ADD COLUMN IF NOT EXISTS last_ping_at TIMESTAMPTZ,
	ADD COLUMN IF NOT EXISTS ping_started_at TIMESTAMPTZ;
CREATE UNIQUE INDEX IF NOT EXISTS idx_monitors_heartbeat_token ON monitors (heartbeat_token) WHERE heartbeat_token IS NOT NULL;

-- One URL can now be monitored twice when the requests differ, like two
-- queries to the same GraphQL endpoint. Heartbeats have no target.
DROP INDEX IF EXISTS idx_monitors_workspace_target;
CREATE UNIQUE INDEX IF NOT EXISTS idx_monitors_workspace_request
	ON monitors (workspace_id, protocol, target, COALESCE(port, 0), md5(COALESCE(http_options::text, '')))
	WHERE protocol <> 'heartbeat';

-- Where an HTTP check's time went.
ALTER TABLE monitor_checks
	ADD COLUMN IF NOT EXISTS dns_ms REAL,
	ADD COLUMN IF NOT EXISTS connect_ms REAL,
	ADD COLUMN IF NOT EXISTS tls_ms REAL,
	ADD COLUMN IF NOT EXISTS wait_ms REAL,
	ADD COLUMN IF NOT EXISTS download_ms REAL;
