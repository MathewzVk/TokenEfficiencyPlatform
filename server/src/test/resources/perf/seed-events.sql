-- Synthetic event generator for performance testing. ${EVENTS} is replaced by the harness (or use sed for psql).
-- Requires projects 1, 2, 3 to exist. Project 1 gets 70% of events, project 2 20%, project 3 10%.
-- Timestamps are spread over the last 400 days. Mix of event kinds (see "kind"):
--   normal 80%, technique (savings) 8%, sent_exceeds_original 3%, unpriced 3%, usage_unavailable 2%,
--   stream_interrupted 2%, approximate_cost 2%. About 300 distinct developers (skewed), 4 sources, 8 models.
-- Prices used: input $3/M, cached $0.30/M, cache write $3.75/M, output $15/M (synthetic, not real prices).
INSERT INTO events (event_id, project_id, model, provider, tokens_original, tokens_sent, cached_tokens,
                    cache_creation_tokens, output_tokens, reasoning_tokens, cost_actual, cost_without_savings, unpriced,
                    data_quality, latency_ms, source, user_id, tags, technique_applied, created_at)
WITH base AS (
    SELECT g, random() AS rk, random() AS rp, random() AS ru, random() AS rs, random() AS rm, random() AS rt,
           random() AS rc, random() AS ro, random() AS rd
    FROM generate_series(1, ${EVENTS}) g OFFSET 0
), shaped AS (
    SELECT rk, rc, ro,
           CASE WHEN rp < 0.70 THEN 1 WHEN rp < 0.90 THEN 2 ELSE 3 END AS project_id,
           (ARRAY['claude-code', 'sdk', 'agent', 'unknown'])[1 + floor(rs * 4)::int] AS source,
           'dev-' || lpad(floor(power(ru, 2) * 300)::int::text, 3, '0') AS user_id,
           (ARRAY['anthropic/model-a', 'anthropic/model-b', 'anthropic/model-c', 'openai/model-d', 'openai/model-e',
                  'openai/model-f', 'openai/model-g', 'anthropic/model-h'])[1 + floor(rm * 8)::int] AS pm,
           (500 + floor(power(rt, 3) * 200000))::bigint AS sent,
           now() - (rd * interval '400 days') AS created_at,
           CASE WHEN rk < 0.80 THEN 'normal' WHEN rk < 0.88 THEN 'tech' WHEN rk < 0.91 THEN 'neg'
                WHEN rk < 0.94 THEN 'unpriced' WHEN rk < 0.96 THEN 'unavail' WHEN rk < 0.98 THEN 'interrupted'
                ELSE 'approx' END AS kind
    FROM base
), calc AS (
    SELECT *,
           CASE WHEN kind IN ('normal', 'tech', 'neg', 'unpriced') THEN floor(sent * rc * 0.8)::bigint ELSE 0 END AS cached,
           CASE WHEN kind = 'approx' THEN floor(sent * 0.2)::bigint ELSE 0 END AS creation,
           (50 + floor(power(ro, 2) * 4000))::bigint AS out,
           CASE kind WHEN 'tech' THEN floor(sent * 0.3 * rc)::bigint WHEN 'neg' THEN -floor(sent * 0.1)::bigint ELSE 0 END AS removed
    FROM shaped
), priced AS (
    SELECT *,
           round(((sent - cached - creation) * 3::numeric + cached * 0.3 + creation * 3.75
                  + (CASE WHEN kind = 'interrupted' THEN 0 ELSE out END) * 15::numeric) / 1000000.0, 10) AS cost
    FROM calc
)
SELECT gen_random_uuid(), project_id,
       CASE WHEN kind = 'unpriced' THEN 'mystery-model' ELSE split_part(pm, '/', 2) END,
       split_part(pm, '/', 1),
       CASE WHEN kind = 'unavail' THEN NULL ELSE sent + removed END,
       CASE WHEN kind = 'unavail' THEN NULL ELSE sent END,
       CASE WHEN kind = 'unavail' THEN NULL ELSE cached END,
       CASE WHEN kind = 'approx' THEN creation END,
       CASE WHEN kind IN ('unavail', 'interrupted') THEN NULL ELSE out END,
       NULL,
       CASE WHEN kind IN ('unpriced', 'unavail') THEN NULL ELSE cost END,
       CASE WHEN kind IN ('unpriced', 'unavail') THEN NULL ELSE round(cost + removed * 3::numeric / 1000000.0, 10) END,
       kind = 'unpriced',
       CASE kind WHEN 'neg' THEN ARRAY['sent_exceeds_original'] WHEN 'unavail' THEN ARRAY['usage_unavailable']
                 WHEN 'interrupted' THEN ARRAY['stream_interrupted', 'approximate_cost']
                 WHEN 'approx' THEN ARRAY['approximate_cost'] ELSE ARRAY[]::text[] END,
       100 + floor(random() * 3000)::bigint,
       source, user_id, '{}'::jsonb,
       CASE WHEN kind IN ('tech', 'neg') THEN 'tool-output-compression' END,
       created_at
FROM priced;
