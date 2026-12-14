-- Counts and tags only. No prompt or response content is ever stored.
CREATE TABLE events (
    id                   BIGSERIAL PRIMARY KEY,
    event_id             UUID           NOT NULL,
    project_id           BIGINT         NOT NULL REFERENCES projects (id),
    model                TEXT           NOT NULL,
    provider             TEXT           NOT NULL,
    tokens_original      BIGINT         NOT NULL CHECK (tokens_original >= 0),
    tokens_sent          BIGINT         NOT NULL CHECK (tokens_sent >= 0),
    cached_tokens        BIGINT         NOT NULL CHECK (cached_tokens >= 0),
    output_tokens        BIGINT         NOT NULL CHECK (output_tokens >= 0),
    reasoning_tokens     BIGINT CHECK (reasoning_tokens >= 0),
    cost_actual          NUMERIC(20, 10),
    cost_without_savings NUMERIC(20, 10),
    unpriced             BOOLEAN        NOT NULL,
    latency_ms           BIGINT         NOT NULL CHECK (latency_ms >= 0),
    source               TEXT           NOT NULL,
    user_id              TEXT           NOT NULL,
    tags                 JSONB          NOT NULL DEFAULT '{}'::jsonb,
    technique_applied    TEXT,
    created_at           TIMESTAMPTZ    NOT NULL,
    ingested_at          TIMESTAMPTZ    NOT NULL DEFAULT now(),
    CONSTRAINT uq_events_project_event UNIQUE (project_id, event_id)
);
CREATE INDEX idx_events_project_created ON events (project_id, created_at);
