# Build and test the proxy inside a golang container; binaries land in .\dist
# Usage: .\build.ps1 [all|test|build|live]    (Docker is the only requirement; Go is not needed locally)
#   live = opt-in smoke test against the real providers; needs OPENAI_API_KEY and/or ANTHROPIC_API_KEY in the environment.
param([string]$Target = "all", [string]$GoImage = "golang:1.22")
$ErrorActionPreference = "Continue"  # docker/go write progress to stderr; rely on the exit code instead
$envArgs = @()
if ($Target -eq "live") {
  foreach ($v in "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "LIVE_OPENAI_MODEL", "LIVE_ANTHROPIC_MODEL") {
    if (Test-Path "env:$v") { $envArgs += @("-e", $v) }  # name only: docker copies the value from this shell, nothing is printed
  }
}
# tr strips any CR so the script works even if Windows checked it out with CRLF line endings
docker run --rm @envArgs `
  -v "${PSScriptRoot}:/src" `
  -v tep-go-mod:/go/pkg/mod -v tep-go-build:/root/.cache/go-build `
  -w /src $GoImage sh -c "tr -d '\015' < scripts/in-container.sh | sh -s -- $Target"
exit $LASTEXITCODE
