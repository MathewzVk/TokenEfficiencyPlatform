CREATE TABLE projects (
    id         BIGSERIAL PRIMARY KEY,
    name       TEXT        NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Raw keys are never stored: only the SHA-256 hex digest and a short identifying prefix.
CREATE TABLE api_keys (
    id         BIGSERIAL PRIMARY KEY,
    project_id BIGINT      NOT NULL REFERENCES projects (id),
    key_hash   CHAR(64)    NOT NULL UNIQUE,
    key_prefix TEXT        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at TIMESTAMPTZ
);
CREATE INDEX idx_api_keys_project ON api_keys (project_id);
