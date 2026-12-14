# Token Efficiency Platform

Measures LLM token usage and cost, and (from M4) reduces wasted tokens and proves the savings.
Status: M1 server, M2 proxy (observe mode) and M3 dashboard are implemented. The saver (M4) and the full README
(M5) are not built yet.

- `server/`: Java 21, Spring Boot 3, Postgres, Flyway. Ingestion API, price table, reports, dashboard.
- `proxy/`: Go single binary, OpenAI/Anthropic-compatible pass-through that emits usage events. Built in Docker.
- `docs/event-schema.md`: **the single source of truth for the event schema**, flags, tags and reporting rules.

Prompt and response content is never stored or logged by the server. The proxy keeps content in memory only.

## Server

Requires JDK 21 (`JAVA_HOME` must point to it) and Docker (dev Postgres and Testcontainers).

```
docker compose up -d postgres
cd server
mvn test                      # unit + integration tests (Testcontainers Postgres)
mvn package -DskipTests
java -jar target/tep-server-0.1.0-SNAPSHOT.jar
```

Admin CLI (keys are printed once; only a SHA-256 hash and a short prefix are stored, and keys are never logged):

```
java -jar target/tep-server-0.1.0-SNAPSHOT.jar --tep.cli=create-project --name=demo       # also issues an ingest key
java -jar target/tep-server-0.1.0-SNAPSHOT.jar --tep.cli=create-key --project=demo --scope=read
java -jar target/tep-server-0.1.0-SNAPSHOT.jar --tep.cli=import-prices --file=prices.csv
```

Copy `server/prices.template.csv`, fill real prices from the official pricing pages, then import. The price table is
empty by default; events for a model with no price are stored as `unpriced` (see `docs/event-schema.md`).

### Keys and scopes

| Scope | Prefix | Can call | Cannot |
|---|---|---|---|
| `ingest` | `tep_` | `POST /v1/events` | reports, dashboard |
| `read` | `tepr_` | `GET /v1/reports/*`, sign in to `/dashboard` | `POST /v1/events` |

A valid key of the wrong scope gets 403. Existing keys migrated as `ingest`.

### Dashboard

Open `http://127.0.0.1:8080/dashboard` and sign in with a **read** key. It shows spend by day, model, developer and
source, tokens and dollars saved, cache hit rate, the largest requests, and a data-quality panel. All dates are UTC.
Aggregation rules are in `docs/event-schema.md` (Reporting rules).

- The sign-in key goes in a POST body only (never a URL, log or template). The session cookie is `HttpOnly`,
  `SameSite=Strict`, bound to one project, expires after 8 hours (`TEP_SESSION_TIMEOUT`), and is checked against the
  key on every request, so revoking a key ends its sessions. Sign-in and logout are CSRF-protected, and failed sign-ins
  are rate limited (5 per 15 minutes per address).
- Pages send `Content-Security-Policy: default-src 'self'; script-src 'none'` and load nothing from the network. All
  template output uses `th:text` (escaped).
- The server binds to `127.0.0.1` by default. Remote access is an explicit choice: set `TEP_BIND_ADDRESS`. The session
  cookie is then marked `Secure`, and the server logs a warning unless TLS is configured (`server.ssl.*`) or you declare
  a TLS-terminating proxy with `TEP_BEHIND_TLS=true`.
- JSON reports for read keys: `/v1/reports/{summary,by-day,by-model,by-user,by-source,largest-requests}?from=YYYY-MM-DD&to=YYYY-MM-DD`
  (default last 30 days, max 366).

Operational settings (environment variables):

| Variable | Default | Meaning |
|---|---|---|
| `TEP_DB_POOL_SIZE` | 10 | Postgres connection pool size. The six dashboard queries run concurrently and borrow connections from it. |
| `TEP_DASHBOARD_CACHE_TTL` | 30s | Dashboard result cache, keyed by (project, date range), bounded to 200 entries; concurrent loads of the same key share one computation. `0` disables it. Dashboards can be up to this old; `/v1/reports/*` is never cached. |
| `TEP_TRUSTED_PROXIES` | empty | Proxy IPs/CIDRs whose `X-Forwarded-For` is trusted for the sign-in rate limit. By default the limiter keys on the connection address and ignores `X-Forwarded-For`. |
| `TEP_SESSION_TIMEOUT` | 8h | Dashboard session lifetime. |
| `TEP_BIND_ADDRESS`, `TEP_BEHIND_TLS` | `127.0.0.1`, false | See above. |

Things to know:

- **Sessions are in memory.** A server restart signs everyone out (they just sign in again with their read key).
- **Retention and partitioning (not implemented).** The `events` table grows without bound and has no retention policy.
  At the measured 1M events it is about 200 MB of table plus 115 MB of indexes. Before it gets much larger, plan to
  (a) partition `events` by month on `created_at` (the dashboard always filters by a bounded date range, so partition
  pruning applies), and (b) drop or archive old partitions on a schedule. This is a note only; no code yet.
- `events_pkey` is kept deliberately.

### Performance test (opt-in)

```
scripts/perf.sh [EVENTS]          # bash;   .\scripts\perf.ps1 -Events 1000000  in PowerShell
```
One command: seeds 1,000,000 synthetic events (`server/src/test/resources/perf/seed-events.sql`: priced, unpriced,
usage-unavailable, stream-interrupted, approximate, negative-savings, three projects), runs `EXPLAIN (ANALYZE, BUFFERS)`
on every dashboard query, times the page cold (result cache cleared) and under 20 concurrent loads, and saves the report to
`perf-reports/perf-<timestamp>.txt`. It **fails** if the default 30-day page for the biggest project takes 1 second or
more (median of 7 cold runs) or if any concurrent load errors. `.github/workflows/nightly.yml` runs it nightly with the
full test suites and uploads the report as an artifact (assumes GitHub Actions; delete the file for another CI).

## Proxy

Build, test and cross-compile inside a `golang` container (Docker is the only requirement; Go is not needed locally):

```
cd proxy
.\build.ps1          # PowerShell;  ./build.sh  or  make  elsewhere. Runs vet, FAST tests with -race (-short), then builds ./dist
.\build.ps1 ci       # the full suite (adds the slow CLI tests, about 80 s under -race) and the build: what CI runs
.\build.ps1 full     # full suite only
```
The slow CLI tests analyse about 70 recordings and are skipped under `-short`; the nightly workflow runs `ci`.
Binaries: windows/amd64, linux/amd64 and arm64, darwin/amd64 and arm64.

Run it (every option is commented in `proxy/config.example.yaml`; precedence: YAML < env < CLI flags):

```
set TEP_API_KEY=tep_...        # the ingest key, from the environment only (never in YAML)
tep-proxy --server-url=http://127.0.0.1:8080 --source=claude-code
```
Point your tool's base URL at `http://127.0.0.1:8787`. The client's own provider key is passed through unchanged.
Optional per-request headers (stripped before forwarding): `X-TEP-User`, `X-TEP-Project`, `X-TEP-Source`,
`X-TEP-Tag-<name>` (see `docs/event-schema.md` for normalization, reserved keys, how a duplicate-key "winner" is chosen
(alphabetical) and the `X-TEP-Warning` response header, which can be turned off with `warning_header: false` /
`TEP_WARNING_HEADER=false`).

### Capture and analyze (M4a: measure before building a saver)

**Use capture only on your own sessions or on data you have explicit permission to record. Recordings contain source
code, file contents, secrets and model output.** Capture is off by default and can be enabled only with the command-line
flag (not by YAML or environment variables):

```
tep-proxy --capture=C:\recordings\tep [--capture-max-mb=500] [--capture-redact=true]
```
- A loud warning is logged at startup and every hour. Nothing is ever uploaded: the capture and analyze packages import no
  network code (a test enforces it).
- Files: `<dir>/<yyyymmdd>/<unix-ms>-<id>.json` (one request/response pair each) plus `CAPTURE_README.txt`. The directory is
  0700 and files 0600 on Unix; on Windows the ACL is restricted to the current user and SYSTEM and verified with `icacls`,
  otherwise capture refuses to start. It also refuses a directory inside a git repository (override:
  `--capture-allow-in-repo`).
- Stored: the request body, the decoded response body (SSE kept as raw text), status, latency, and an **allowlist** of headers
  (content-type, anthropic-version, anthropic-beta, user-agent; `Authorization`, `x-api-key` and cookies are never kept).
  Only 2xx responses to tracked endpoints are recorded.
- Redaction (default on, best-effort) replaces well-known secret formats (provider keys, AWS/GitHub/Slack/Google tokens,
  JWTs, bearer tokens, private keys) in **requests and responses** and records how many it replaced. It does not catch
  everything; treat recordings as sensitive regardless.
- The disk cap **stops** capturing; it never deletes anything. Remove recordings explicitly:
  `tep-proxy captures list --dir D`, `tep-proxy captures delete --dir D --session ID | --older-than 7d | --all [--yes]`
  (asks for confirmation; deletion on SSDs is not guaranteed to be unrecoverable).

```
tep-proxy analyze --dir D --prices prices.csv [--min-lines 200 --min-bytes 8192] [--json]
```
Reports **start with a verdict** computed by a rule fixed (revised once) before any real data was analysed:
- Sessions with fewer than 5 requests are excluded from the verdict; the report says how many sessions and requests.
- Primary metric: the pooled, cost-weighted share of total input cost that sits in NEW tool_result blocks above the
  compression thresholds (a x b), over the remaining sessions.
- Guard: the same figure with the largest session (by input cost) removed. The median across the remaining sessions is
  reported for context.
- "Saver worthwhile" only if the primary metric is at least 10% AND the leave-largest-out figure is at least 5%. Otherwise
  "saver not justified on these sessions" with alternatives. If fewer than 3 sessions remain: "insufficient data", no verdict.
- A per-session table shows which sessions are in the verdict and which drive it.

It always prints the ceiling (what 100% removal of that content would save). A price file that looks like a template or
placeholder (name contains template/example/placeholder/synthetic/demo, SYNTHETIC/PLACEHOLDER comment, REPLACE_ME or all-zero
rows) triggers a loud "PLACEHOLDER PRICES: results are not meaningful" banner above the verdict. The report also prints the
calibration error measured on your sessions and warns if its p95 exceeds 20%. **Only 2xx responses to tracked endpoints are
captured, so error responses and retries are invisible to analyze.** It also reports where tokens and cost go by category (system prompt,
tool schemas, user text, assistant history, tool results, other) split into new vs repeated, the cache hit rate, and the
token-estimate calibration error against provider-reported usage. Prices come from a CSV you fill in
(`proxy/analyze-prices.template.csv`); there is no built-in price list. Any request with cache-creation tokens is reported as
approximate because the write TTL (5m/1h) is not modeled yet. `tep-proxy captures synth --dir D` writes fake sessions for
demos.

Optional exact counts (`--ground-truth=count-tokens`, off by default): sends the recorded requests to Anthropic's token
counting endpoint (free, per-tier requests-per-minute limits; the docs call the count an estimate). It prints exactly what
will be sent and requires you to type `send`; the key is read from `ANTHROPIC_API_KEY` only. The client lives in its own
package and is unreachable without the flag and the confirmation (tests with a spy).

The saver for the later milestone will be for a **single proxy instance per conversation**. It will keep an in-memory,
bounded (LRU) replay table so previously compressed blocks are re-sent byte-identically (the provider's cache needs the same
bytes it saw before). A proxy restart empties the table (one cache re-write for open conversations), `X-TEP-Saver:
off-strict` forwards every byte unchanged (also one re-write), and two proxy instances would not share the table. Not built
yet.

### Proxy overhead (method and caveat)

Measured by `TEP_BENCH=1 go test -run Overhead -v ./internal/proxy` (in the golang container): a mock provider and the
proxy on the same machine over loopback, 3000 non-streaming POSTs and 300 SSE requests per path, direct vs through the
proxy, interleaved in blocks, with the event emitter running. Median added latency was about 0.2 to 0.3 ms
(non-streaming) and about 0.2 ms to the first SSE byte, p95 under 1 ms. **Caveat:** loopback and a mock provider only. It
measures the proxy's own work, not real network, TLS or provider latency, and the figures vary run to run (they were
higher when other work shared the CPU). Re-measure against the real providers before relying on a number.

### Live smoke test (opt-in, costs a fraction of a cent)

```
$env:OPENAI_API_KEY = "..."; $env:ANTHROPIC_API_KEY = "..."
.\build.ps1 live
```
Never part of the default run (it sits behind the `live` build tag). Each provider runs only if its key is set. It sends
tiny prompts (about 32 output tokens max, non-streaming and streaming) and checks the emitted event against the usage the
provider returned in the same response. The models are not hardcoded: they come from `proxy/live.config.yaml`
(defaults: the cheapest models on the providers' pricing pages when it was written) or the `LIVE_OPENAI_MODEL` /
`LIVE_ANTHROPIC_MODEL` environment variables. The test prints the models and the token counts it used.

## Cost formulas

Defined in `docs/event-schema.md` (Cost formulas): `cost_without_savings` prices removed tokens at the normal uncached
input rate and keeps `cached_tokens` unchanged, because the stable prefix is never modified.

## Notes

- **OpenAI cache writes.** `prompt_tokens_details.cache_write_tokens` is stored only as the tag
  `openai_cache_write_tokens`. OpenAI's pricing page (https://developers.openai.com/api/docs/pricing) now shows separate
  "30m write" and "12h write" rates for some models, so a mapping is possible, but it needs two TTL tiers that the price
  table cannot yet represent. Anthropic has the same 5m/1h split
  (https://platform.claude.com/docs/en/about-claude/pricing). See "Known limits of the price model" in
  `docs/event-schema.md`.
- **Bill reconciliation.** Costs are computed from provider-reported usage and the price table. Reconciling against a
  provider invoice is not built; a CSV-import check is planned for later.
- **Observe mode** never modifies requests. `tokens_original == tokens_sent` and savings are zero.
