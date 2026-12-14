# The one command for the dashboard performance test (1M synthetic events by default).
#   .\scripts\perf.ps1 [-Events 1000000]
# Needs Docker (Testcontainers) and JDK 21 (JAVA_HOME). The report is saved to perf-reports\perf-<timestamp>.txt.
# Exit status is non-zero if the default 30-day page takes 1 second or more (median of 7 cold runs) on the large
# dataset, or if any of 20 concurrent loads fails.
param([long]$Events = 1000000)
$root = Split-Path -Parent $PSScriptRoot
Push-Location "$root\server"
mvn -B test "-Dtest=DashboardPerfIT" "-Dtep.perf=true" "-Dtep.perf.events=$Events"
$status = $LASTEXITCODE
New-Item -ItemType Directory -Force "$root\perf-reports" | Out-Null
if (Test-Path target\perf-report.txt) {
  $stamp = Get-Date -Format "yyyyMMdd-HHmmss"
  Copy-Item target\perf-report.txt "$root\perf-reports\perf-$stamp.txt"
  Write-Host "report saved: perf-reports\perf-$stamp.txt"
  Select-String -Path target\perf-report.txt -Pattern '^>>>' | ForEach-Object { $_.Line }
}
Pop-Location
exit $status
