#!/usr/bin/env bash
# The one command for the dashboard performance test (1M synthetic events by default).
#   scripts/perf.sh [EVENTS]        e.g. scripts/perf.sh 1000000
# Needs Docker (Testcontainers) and JDK 21 on PATH. The report is saved to perf-reports/perf-<timestamp>.txt.
# Exit status is non-zero if the default 30-day page takes 1 second or more (median of 7 cold runs) on the large
# dataset, or if any of 20 concurrent loads fails.
set -uo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
events="${1:-1000000}"
cd "$root/server"
mvn -B test -Dtest=DashboardPerfIT -Dtep.perf=true -Dtep.perf.events="$events"
status=$?
mkdir -p "$root/perf-reports"
if [ -f target/perf-report.txt ]; then
  stamp="$(date +%Y%m%d-%H%M%S)"
  cp target/perf-report.txt "$root/perf-reports/perf-$stamp.txt"
  echo "report saved: perf-reports/perf-$stamp.txt"
  grep -E '^>>>' target/perf-report.txt || true
fi
exit "$status"
