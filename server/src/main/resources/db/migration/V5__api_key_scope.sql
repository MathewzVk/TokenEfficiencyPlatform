-- ingest keys may only call /v1/events; read keys may only call /v1/reports/* and sign in to /dashboard.
-- Existing keys become ingest keys.
ALTER TABLE api_keys ADD COLUMN scope TEXT NOT NULL DEFAULT 'ingest' CHECK (scope IN ('ingest', 'read'));
