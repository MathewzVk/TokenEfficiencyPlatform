# Event schema (single source of truth)

Status: reflects the implemented server (M1) and proxy (M2). Precedence for conflicts: decisions in the project
thread > the master prompt > the PDF plan. **Do not change this schema without approval.** Any change must update
this file, the Flyway migration, `EventRequest.java`, and `proxy/internal/events/emitter.go` together.

An event is one LLM API call. Two representations exist:

- **Ingestion payload**: what clients send in `POST /v1/events`. It does not contain cost fields.
- **Stored event**: the payload plus server-computed fields (costs, flags, ids). This is the "logical event" the
  dashboard reads.

## Hard rules

- Only counts, names and tags are stored. **Prompt and response content is never sent to or stored on the server.**
- Unknown payload fields are ignored and counted (`ignored_unknown_fields`), except `cost_actual` and
  `cost_without_savings`, which are rejected per event: the server computes them.
- Observe mode: `tokens_original == tokens_sent`, `technique_applied` is null, savings are zero.
- Billed token counts come from provider-reported usage. They are never independently tokenized or guessed.

## Token semantics

| Term | Meaning |
|---|---|
| `tokens_sent` | Provider-reported **total input tokens** for the request as sent, including cached reads and cache writes. Anthropic: `input_tokens + cache_read_input_tokens + cache_creation_input_tokens`. OpenAI: `prompt_tokens` (Chat Completions) or `input_tokens` (Responses). |
| `tokens_original` | `tokens_sent` + estimated tokens removed by the saver. Equal to `tokens_sent` when nothing was removed. The full original request is never tokenized independently, so the two stay consistent. |
| `cached_tokens` | Cache **reads**; a subset of `tokens_sent`. |
| `cache_creation_tokens` | Cache **writes** (Anthropic `cache_creation_input_tokens`); a subset of `tokens_sent`, disjoint from `cached_tokens`. |
| `output_tokens` | Provider-reported output tokens (includes reasoning tokens). |
| `reasoning_tokens` | Subset of `output_tokens`; billed at the output rate, never added again. |

Units: all token fields are integer counts. `latency_ms` is integer milliseconds. Costs are USD.

## Ingestion payload fields (`POST /v1/events`, JSON, snake_case)

Request body: `{ "events": [ <event>, ... ] }`, 1..500 events. Auth: `Authorization: Bearer tep_...` (the key
determines the project).

| Field | Type | Required | Nullable | Notes |
|---|---|---|---|---|
| `event_id` | UUID string | yes | no | Client-generated. Unique per project; a repeat is "accepted (duplicate)" and not stored twice. Makes retries safe. |
| `model` | string (<=200) | yes | no | As reported by the provider; falls back to the request's model, then `unknown`. |
| `provider` | string (<=100) | yes | no | `anthropic` or `openai` from the proxy. Together with `model` it is the price lookup key. |
| `tokens_original` | integer >= 0 | yes* | no* | *Absent only when `usage_unavailable` is true, or when `stream_interrupted` is true and nothing was observed. With `stream_interrupted`, `tokens_sent` and `tokens_original` must be both present or both absent. |
| `tokens_sent` | integer >= 0 | yes* | no* | As above. |
| `cached_tokens` | integer >= 0 | yes* | no* | As above (with `stream_interrupted`: present only if observed, and requires `tokens_sent`). Must be <= `tokens_sent`. |
| `cache_creation_tokens` | integer >= 0 | no | yes | Null is treated as 0. Sent by the proxy for Anthropic only (may be 0); null for OpenAI. `cached_tokens + cache_creation_tokens` must be <= `tokens_sent`. |
| `output_tokens` | integer >= 0 | yes* | no* | As above. With `stream_interrupted` it is present only if the final output usage was actually observed. |
| `reasoning_tokens` | integer >= 0 | no | yes | Must be <= `output_tokens`. Null when the provider does not report it separately (Anthropic). |
| `usage_unavailable` | boolean | no | yes | The response **completed** but the provider sent no usable usage. If true, **all** token fields (original, sent, cached, cache_creation, output, reasoning) must be absent. Stored as NULL, costs NULL. Never guessed. |
| `stream_interrupted` | boolean | no | yes | The connection broke **before the final usage** arrived. Only counts that were actually observed are sent (e.g. Anthropic input counts from `message_start`); unobserved counts are absent and stored as NULL, never estimated. Mutually exclusive with `usage_unavailable`. The server computes a lower-bound cost from the observed counts (unobserved counts treated as 0) and marks `approximate_cost`. |
| `latency_ms` | integer >= 0 | yes | no | Proxy: from request received to end of response (end of stream for SSE). Time to first byte is in `tags.ttfb_ms`. |
| `source` | string (<=100) | yes | no | Tool label, e.g. `claude-code`, `sdk`, `agent`. Proxy default `unknown`. |
| `user_id` | string (<=200) | yes | no | Stored exactly as resolved, unless the proxy runs with `user_id_mode=hash`, in which case it is the SHA-256 hex digest of the resolved value. |
| `project_id` | integer | no | yes | Optional. Must equal the API key's project, otherwise the event is rejected. The key decides the project. |
| `tags` | object, string values only | no | yes | See Tags. Max 20 keys, max 2048 bytes serialized. Null is stored as `{}`. |
| `technique_applied` | string (<=100) | no | yes | Saver technique name, e.g. `tool-output-compression`. Null in observe mode. |
| `created_at` | ISO-8601 instant | no | yes | When the call happened. Used only if within 24h past / 5min future of server time; otherwise server time is used and `timestamp_out_of_range` is set. Missing means server time (no flag). |

Validation failures are per event (see Response). Negative numbers, cached/cache-creation/reasoning subset
violations, wrong types, non-string tag values, more than 20 tag keys and oversized tags are rejected. Error
messages name the field and never echo values.

## Stored event (database table `events`)

All payload fields above, plus:

| Column | Type | Nullable | Notes |
|---|---|---|---|
| `id` | bigserial | no | Internal primary key. |
| `project_id` | bigint FK | no | From the API key. |
| `cost_actual` | numeric(20,10) USD | yes | See Cost formulas. Null when `unpriced` or `usage_unavailable`. |
| `cost_without_savings` | numeric(20,10) USD | yes | See Cost formulas. Same nullability. |
| `unpriced` | boolean | no | True when no price row exists for (`provider`, `model`) at the event time. Costs are then NULL. |
| `data_quality` | text[] | no | Zero or more flags, see below. Default empty. |
| `ingested_at` | timestamptz | no | Server insert time. |
| `created_at` | timestamptz | no | The effective event time (client time if sane, else server time). |

Column types for payload fields: token counts and `latency_ms` are `bigint`; `tags` is `jsonb`; the four token
columns plus `cached_tokens`, `cache_creation_tokens`, `reasoning_tokens` are nullable in the table.
Unique constraint: `(project_id, event_id)`. Index: `(project_id, created_at)`.

## Cost formulas

With N = `tokens_sent`, c = `cached_tokens`, w = `cache_creation_tokens` (null = 0), prices per 1M tokens from the
price row with the latest `effective_from` <= effective event time:

```
cost_actual          = (N - c - w) * input + c * cached_input + w * cache_write + output_tokens * output
removed              = tokens_original - tokens_sent            (negative if the technique expanded content)
cost_without_savings = cost_actual + removed * input             (removed tokens at the normal uncached input rate)
savings              = cost_without_savings - cost_actual = removed * input
```

`cached_tokens` and `cache_creation_tokens` are identical in "original" and "sent": the stable prefix is never
modified. Missing `cached_input` price: reads bill at `input`. Missing `cache_write` price: writes bill at `input`
and the event is flagged `approximate_cost`.

## Data-quality flags (`data_quality`)

Flags are recorded, never hidden. Dashboards should show counts of flagged events.

| Flag | Set by | Meaning |
|---|---|---|
| `sent_exceeds_original` | server | `tokens_sent > tokens_original`. Accepted as-is; savings are negative. Signals that a technique expanded content or an estimate was off. |
| `approximate_cost` | server | The cost is an approximation: either the event has cache-creation tokens but the price row has no `cache_write_per_mtok` (those tokens were priced at the input rate), or the event is `stream_interrupted` and a cost could be computed from the observed counts only (a lower bound). Not set when no cost could be computed. |
| `timestamp_out_of_range` | server | Client `created_at` was more than 24h in the past or 5min in the future; server time was used instead. |
| `pricing_tier_unmodeled` | server | The event may have been billed on a price tier the price row does not model: either `tokens_sent` exceeds the price row's `standard_max_input_tokens` (the prompt-size threshold above which the provider prices differently), or the reported `tags.service_tier` is not one of the configured standard tiers. Always accompanied by `approximate_cost`. Only evaluated when a price was found. An event with no `service_tier` tag is treated as standard. |
| `stream_interrupted` | proxy via payload field | The connection broke before the final usage arrived. Observed counts are kept; unobserved counts are NULL (never estimated). Costs are a lower bound, so `approximate_cost` is also set whenever a cost could be computed. Excluded from savings totals. |
| `usage_unavailable` | proxy via payload field | The response **completed** but the provider reported no usable usage (stream without usage, unsupported encoding, parse failure). Token fields and costs are NULL. The reason is in `tags.usage_unavailable_reason`. If the connection broke instead, the event is `stream_interrupted`, not this. |

Not a flag but related: the boolean column `unpriced` (no price for the model at event time).

## Tags

JSON object, string keys and string values only, max 20 keys, 2048 bytes. Used for dimensions that are not columns.

Set by the proxy (reserved; client headers cannot override them):

| Key | Value |
|---|---|
| `status` | Provider HTTP status code, e.g. `200`. Events are emitted only for 2xx responses. |
| `stream` | `true` or `false`. |
| `ttfb_ms` | Milliseconds from request received to first response byte. |
| `usage_unavailable_reason` | Only with `usage_unavailable`: `not_reported` (response ended normally without usage), `unsupported_encoding` (e.g. `br`, `zstd`), `gzip_error`, `parse_overflow`. |
| `service_tier` | The processing tier the provider reported for the response, verbatim: Anthropic `usage.service_tier` (`standard`, `priority`, `batch`) or OpenAI `service_tier` (`auto`, `default`, `flex`, `scale`, `priority`, `fast`). Absent when the provider did not report one. The server treats `standard` (Anthropic) and `default` (OpenAI, "standard pricing" per its docs) as standard; any other value marks the event `pricing_tier_unmodeled`. The standard values are configurable (`tep.pricing.standard-tiers.*`). |
| `ua` | The caller's raw `User-Agent`, control characters removed, max 200 chars. For information only: **it is never used to infer `source`.** |
| `openai_cache_write_tokens` | OpenAI `cache_write_tokens`, when > 0. Kept as a tag only; not mapped to `cache_creation_tokens` until its billing is confirmed. |

User-supplied, via `X-TEP-Tag-<name>` request headers (max 10 tags, value <= 100 chars): any custom dimension.
**`customer_id` and `feature` are tag keys (`tags.customer_id`, `tags.feature`), not columns,** until SDK work is
approved. No dashboard view depends on them.

Normalization: the header name is lowercased and `-` becomes `_`, so `X-TEP-Tag-Customer-Id: cust_42` becomes
`tags.customer_id` (header names containing underscores are unreliable through gateways such as nginx). The resulting
key must match `[a-z0-9_]{1,40}`. Rules:

- Two headers that map to the same key: one wins and the proxy adds a warning. Go does not preserve header order, so
  the winner is deterministic rather than "last on the wire": **"winner" means the header name that sorts last
  alphabetically** (so `X-TEP-Tag-Team_Name` beats `X-TEP-Tag-Team-Name`).
- A user tag whose key equals a reserved proxy key (`service_tier`, `status`, `stream`, `ttfb_ms`, `usage_unavailable_reason`,
  `openai_cache_write_tokens`, `ua`) is dropped and a warning is added. User tags can never override reserved keys.
- Warnings are returned to the caller in an additive `X-TEP-Warning` response header, for example
  `reserved_tag_dropped:status; duplicate_tag_key:team_name`. They contain key names only, never values. The header is
  absent when there is nothing to report. No provider header is changed.
- Invalid keys (`invalid_tag_key`) and tags beyond the limit (`tag_limit_reached`) are dropped with a warning too.

## Reporting rules (dashboard and `/v1/reports/*`)

Every query is scoped by the authenticated project (from the read key or session, never a request parameter) and a
half-open UTC range. Dates are UTC calendar days, `from` and `to` inclusive, default last 30 days, maximum 366 days.
Money is `NUMERIC` in the database and `BigDecimal` in Java; no float or double is used on the money path.

| Metric | Rule |
|---|---|
| Spend | `SUM(cost_actual)` over events that have a cost. Includes `approximate_cost` events (shown with a caveat). Excludes events whose cost is NULL (`unpriced`, `usage_unavailable`, and `stream_interrupted` events with nothing observed). |
| Lower bound | `stream_interrupted` events contribute only observed counts (unobserved counted as 0), so spend and token totals that include them are **lower bounds**. The dashboard labels them ("Spend (lower bound)", `≥` prefixes, a LOWER BOUND caveat). JSON reports carry `lower_bound` (true if any such event is included), `lower_bound_spend` (the part of `spend` coming from them) and `lower_bound_events` on the summary, and `lower_bound_events` on every day and group row. |
| Tokens sent / cached / output | Sums over events that reported them (NULL counts excluded). |
| Cache hit rate | `SUM(cached_tokens) / SUM(tokens_sent)`; null when there are no tokens. |
| Tokens saved, dollars saved | Only events with `technique_applied IS NOT NULL`, both counts and both costs present, and not flagged `usage_unavailable` or `stream_interrupted`. `sent_exceeds_original` events are included, so negative savings stay negative. `approximate_cost` events are included with a visible caveat. In observe mode savings are zero. |
| Excluded events | Events with NULL counts or cost (`usage_unavailable`, `stream_interrupted`, `unpriced`) are never silently dropped: the data-quality panel shows how many events carry each flag. |
| By model / developer / source | Top 50 groups by spend plus one aggregated "Other" row, sorted by spend. By-developer and by-source never depend on `tags.customer_id` or `tags.feature`. |
| Largest requests | Groups by (provider, model, source) with the highest average `tokens_sent`. |
| Top wasteful request types | Not available until M4. |

Access: `/dashboard` and `/v1/reports/*` need a **read** key (`api_keys.scope = 'read'`); `/v1/events` needs an
**ingest** key. A valid key of the wrong scope gets 403 from the API and cannot sign in to the dashboard.

## Identity resolution (proxy)

| Field | Order, first match wins |
|---|---|
| `user_id` | `X-TEP-User` header, then `TEP_USER_ID`/config `user_id`, then OS username. Then `user_id_mode` (`plain` default, or `hash` = SHA-256 hex). |
| `source` | `X-TEP-Source` header, then config `source`, default `unknown`. |
| `project_id` | `X-TEP-Project` header, then config `project_id`, else omitted. |
| tags | `X-TEP-Tag-*` headers. |

All `X-TEP-*` headers are stripped before the request is forwarded to the provider.

## Response of `POST /v1/events`

- `401` bad, missing or revoked key. `400` malformed JSON, body without an `events` array, or batch size outside
  1..500. Nothing is stored.
- `200` every event accepted (or a duplicate). `207` at least one event failed.
- Body: `{ "accepted": n, "duplicates": n, "failed": n, "ignored_unknown_fields": n, "results": [ ... ] }` with one
  result per event: `{ "index": i, "status": "accepted" | "accepted (duplicate)" | "error", "unpriced": bool,
  "data_quality": [flags], "error": "reason without values" }`.

## Intentional differences from the PDF plan's sample event

- `cost_actual` / `cost_without_savings` are in the stored event but **not** in the ingestion payload.
- `customer_id` and `feature` are tags, not columns (see above).
- Added on purpose: `event_id`, `provider`, `output_tokens`, `reasoning_tokens`, `cache_creation_tokens`,
  `latency_ms`, `technique_applied`, `created_at`, `project_id`, `usage_unavailable`, `stream_interrupted`,
  `data_quality`, `unpriced`.

## Known limits of the price model

The provider pricing pages show dimensions that a single-rate price row cannot fully express. Cheap guards flag the
affected events as `approximate_cost`; the full model is planned (see the M4 plan).

- **Cache-write TTL tiers** (Anthropic 5m/1h, OpenAI 30m/12h) are priced differently. We store one
  `cache_write_per_mtok` and one `cache_creation_tokens`, so **every event with cache-creation tokens is
  `approximate_cost`**, even when a write price is set. Anthropic's usage does report the split
  (`usage.cache_creation.ephemeral_5m_input_tokens` / `ephemeral_1h_input_tokens`); we do not store it yet.
- **Long-context tiers** (OpenAI above 272K input tokens for some models, Claude Haiku 5.5 above 100K): set
  `standard_max_input_tokens` on the price row (optional last CSV column). Larger prompts are flagged
  `pricing_tier_unmodeled` + `approximate_cost`. The price above the threshold is not modeled.
- **Service tiers** (Anthropic priority/batch, OpenAI flex/priority/fast/scale/auto): captured as `tags.service_tier`;
  a non-standard tier is flagged `pricing_tier_unmodeled` + `approximate_cost`. The non-standard price is not modeled.
  Providers that do not report a tier are treated as standard.
- OpenAI `cache_write_tokens` stays the tag `openai_cache_write_tokens`; it is not mapped to `cache_creation_tokens`.
