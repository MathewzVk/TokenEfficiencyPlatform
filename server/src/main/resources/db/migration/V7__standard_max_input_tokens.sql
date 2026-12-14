-- Cheap guard against unmodeled provider price tiers. Providers price prompts above a context threshold differently
-- (OpenAI above 272K input tokens for some models, Claude Haiku 5.5 above 100K). When this column is set and an event's
-- tokens_sent exceeds it, the event is flagged pricing_tier_unmodeled and approximate_cost. NULL means "no threshold known".
ALTER TABLE model_prices ADD COLUMN standard_max_input_tokens BIGINT CHECK (standard_max_input_tokens > 0);
