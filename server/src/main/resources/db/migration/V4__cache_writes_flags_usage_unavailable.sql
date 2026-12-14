ALTER TABLE model_prices ADD COLUMN cache_write_per_mtok NUMERIC(18, 8) CHECK (cache_write_per_mtok >= 0);

ALTER TABLE events ADD COLUMN cache_creation_tokens BIGINT CHECK (cache_creation_tokens >= 0);
-- Flags such as: sent_exceeds_original, approximate_cost, timestamp_out_of_range, usage_unavailable
ALTER TABLE events ADD COLUMN data_quality TEXT[] NOT NULL DEFAULT '{}';

-- Events whose provider usage was not reported (flag usage_unavailable) store NULL counts, never guesses.
ALTER TABLE events ALTER COLUMN tokens_original DROP NOT NULL;
ALTER TABLE events ALTER COLUMN tokens_sent DROP NOT NULL;
ALTER TABLE events ALTER COLUMN cached_tokens DROP NOT NULL;
ALTER TABLE events ALTER COLUMN output_tokens DROP NOT NULL;

CREATE INDEX idx_events_data_quality ON events USING GIN (data_quality);
