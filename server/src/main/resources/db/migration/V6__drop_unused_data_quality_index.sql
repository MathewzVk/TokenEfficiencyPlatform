-- EXPLAIN (ANALYZE) on 1M events showed no dashboard query uses this GIN index: flags are counted with
-- FILTER aggregates over the already-selected (project_id, created_at) range, never in a WHERE clause.
-- Dropping it saves ~5 MB per 1M events and some write cost. Re-add only if a query filters by flag.
DROP INDEX IF EXISTS idx_events_data_quality;
