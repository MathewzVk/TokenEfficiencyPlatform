#!/usr/bin/env bash
# End-to-end check: mock provider -> real proxy binary -> real server (Postgres) -> dashboard and report API.
# Needs: docker, JDK 21 on PATH, python, curl, a built proxy binary (cd proxy && ./build.sh build).
# Uses a throwaway database "tep_e2e" and ports 18080 (server), 18787 (proxy), 19099 (mock provider).
# Keys are never printed. Set E2E_SKIP_BUILD=1 to reuse server/target/*.jar.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
tmp="$(mktemp -d)"
pids=()
cleanup() {
  for p in "${pids[@]:-}"; do kill "$p" 2>/dev/null || true; done
  sleep 1 # let the server release its database connections
  # Always drop the throwaway database, on success and on failure.
  (cd "$root" && docker compose exec -T postgres psql -U tep -d postgres -c "DROP DATABASE IF EXISTS tep_e2e WITH (FORCE)" >/dev/null 2>&1) || true
  rm -rf "$tmp"
}
trap cleanup EXIT
fail() { echo "E2E FAIL: $*" >&2; echo "--- server log tail ---" >&2; tail -8 "$tmp/server.log" >&2 || true; echo "--- proxy log tail ---" >&2; tail -8 "$tmp/proxy.log" >&2 || true; echo "--- mock log ---" >&2; tail -5 "$tmp/mock.log" >&2 || true; exit 1; }

cd "$root"
docker compose up -d postgres >/dev/null 2>&1
for _ in $(seq 1 30); do docker compose exec -T postgres pg_isready -U tep >/dev/null 2>&1 && break; sleep 1; done
docker compose exec -T postgres psql -U tep -d postgres -c "DROP DATABASE IF EXISTS tep_e2e" -c "CREATE DATABASE tep_e2e" >/dev/null

jar="$root/server/target/tep-server-0.1.0-SNAPSHOT.jar"
if [ -z "${E2E_SKIP_BUILD:-}" ]; then (cd server && mvn -q -B -DskipTests package) || fail "server build"; fi
export TEP_DB_URL="jdbc:postgresql://localhost:5432/tep_e2e"

cli() { java -jar "$jar" --server.port=0 --tep.cli="$1" "${@:2}" 2>&1; }
ingest_key="$(cli create-project --name=e2e | sed -n 's/^ingest API key.*: //p')"
read_key="$(cli create-key --project=e2e --scope=read | sed -n 's/^read API key.*: //p')"
[ -n "$ingest_key" ] && [ -n "$read_key" ] || fail "could not create keys"
printf 'provider,model,input_per_mtok,cached_input_per_mtok,output_per_mtok,effective_from,cache_write_per_mtok\nanthropic,claude-test,3,0.3,15,2025-01-01,3.75\n' > "$tmp/prices.csv"
cli import-prices --file="$tmp/prices.csv" | grep -q "Imported 1" || fail "price import"

java -jar "$jar" --server.port=18080 > "$tmp/server.log" 2>&1 & pids+=($!)
for _ in $(seq 1 40); do curl -sf -o /dev/null http://127.0.0.1:18080/dashboard/login && break; sleep 1; done
curl -sf -o /dev/null http://127.0.0.1:18080/dashboard/login || fail "server did not start"

cat > "$tmp/mock.py" <<'PY'
import http.server, json
USAGE = {"input_tokens": 1000, "cache_read_input_tokens": 4000, "cache_creation_input_tokens": 500, "output_tokens": 200}
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        body = self.rfile.read(int(self.headers.get('Content-Length', 0)))
        if b'"stream":true' in body.replace(b' ', b''):
            start = {"type": "message_start", "message": {"model": "claude-test", "usage": dict(USAGE, output_tokens=1)}}
            delta = {"type": "message_delta", "delta": {"stop_reason": "end_turn"}, "usage": {"output_tokens": 200}}
            data = ("event: message_start\ndata: %s\n\nevent: message_delta\ndata: %s\n\n" % (json.dumps(start), json.dumps(delta))).encode()
            ctype = 'text/event-stream'
        else:
            data = json.dumps({"id": "m", "type": "message", "model": "claude-test", "content": [], "usage": USAGE}).encode()
            ctype = 'application/json'
        self.send_response(200); self.send_header('Content-Type', ctype); self.send_header('Content-Length', str(len(data)))
        self.end_headers(); self.wfile.write(data)
    def log_message(self, *a): pass
http.server.ThreadingHTTPServer(('127.0.0.1', 19099), H).serve_forever()
PY
"${PYTHON:-python}" "$tmp/mock.py" > "$tmp/mock.log" 2>&1 & pids+=($!)
waitfor() { for _ in $(seq 1 40); do [ "$(curl -s -o /dev/null -w '%{http_code}' "$1" 2>/dev/null)" != "000" ] && return 0; sleep 0.5; done; fail "not reachable: $1"; }
waitfor http://127.0.0.1:19099/

case "$(uname -s)" in MINGW*|MSYS*|CYGWIN*) bin="$root/proxy/dist/tep-proxy-windows-amd64.exe" ;;
  Darwin) bin="$root/proxy/dist/tep-proxy-darwin-$(uname -m | sed 's/x86_64/amd64/')" ;;
  *) bin="$root/proxy/dist/tep-proxy-linux-$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')" ;; esac
[ -x "$bin" ] || fail "proxy binary not found: $bin (run proxy/build.sh build)"
TEP_API_KEY="$ingest_key" "$bin" --listen=127.0.0.1:18787 --openai-upstream=http://127.0.0.1:19099 \
  --anthropic-upstream=http://127.0.0.1:19099 --server-url=http://127.0.0.1:18080 --flush-interval=300ms \
  --source=claude-code > "$tmp/proxy.log" 2>&1 & pids+=($!)
waitfor http://127.0.0.1:18787/

send() { # user, stream(true|false)
  curl -sSf -o /dev/null -X POST http://127.0.0.1:18787/v1/messages -H "x-api-key: sk-ant-fake" -H "anthropic-version: 2023-06-01" \
    -H "X-TEP-User: $1" -H "X-TEP-Tag-Feature: demo" -H "content-type: application/json" \
    -d "{\"model\":\"claude-test\",\"max_tokens\":10,\"stream\":$2,\"messages\":[]}" || fail "request through proxy failed"
}
send alice false; send alice false; send bob false; send bob true
sleep 3 # proxy flush interval + delivery

# JSON report API with the read key (key passed via a header file so it never appears in the process list)
printf 'Authorization: Bearer %s\n' "$read_key" > "$tmp/h"
summary="$(curl -sf -H @"$tmp/h" http://127.0.0.1:18080/v1/reports/summary)" || fail "report API"
echo "$summary" | "${PYTHON:-python}" -c "
import sys, json
s = json.load(sys.stdin)
assert s['events'] == 4, s
assert abs(float(s['spend']) - 0.0363) < 1e-9, s            # 4 x 0.009075
assert s['tokens_sent'] == 22000, s                         # 4 x (1000 + 4000 + 500)
assert s['tokens_cached'] == 16000, s
assert s['quality']['unpriced'] == 0 and s['quality']['usage_unavailable'] == 0, s
print('report API ok: events=%d spend=%s' % (s['events'], s['spend']))" || fail "report API values"

# an ingest key must not read reports
printf 'Authorization: Bearer %s\n' "$ingest_key" > "$tmp/h2"
code="$(curl -s -o /dev/null -w '%{http_code}' -H @"$tmp/h2" http://127.0.0.1:18080/v1/reports/summary)"
[ "$code" = "403" ] || fail "ingest key should get 403 from reports, got $code"

# dashboard sign-in with the read key (key sent in the POST body from stdin)
jar="$tmp/jar"
csrf="$(curl -sf -c "$jar" -b "$jar" http://127.0.0.1:18080/dashboard/login | grep -o 'name="_csrf" value="[^"]*"' | sed 's/.*value="//;s/"$//')"
[ -n "$csrf" ] || fail "no csrf token"
code="$(printf 'key=%s&_csrf=%s' "$read_key" "$csrf" | curl -s -o /dev/null -w '%{http_code}' -c "$jar" -b "$jar" --data @- http://127.0.0.1:18080/dashboard/login)"
[ "$code" = "303" ] || fail "sign-in expected 303, got $code"
html="$(curl -sf -b "$jar" http://127.0.0.1:18080/dashboard)" || fail "dashboard"
for want in '$0.0363' 'alice' 'bob' 'claude-test' 'claude-code' 'Available after M4'; do
  echo "$html" | grep -qF -- "$want" || fail "dashboard is missing: $want"
done
echo "$html" | grep -q 'http://\|https://' && fail "dashboard references an external URL"
code="$(printf 'key=%s&_csrf=%s' "$ingest_key" "$csrf" | curl -s -o /dev/null -w '%{http_code}' --data @- -b "$jar" http://127.0.0.1:18080/dashboard/login)"
[ "$code" = "401" ] || fail "ingest key must not sign in, got $code"
echo "E2E OK: proxy -> server -> dashboard (4 events, spend \$0.0363, tags/identity/scopes verified)"
