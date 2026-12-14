#!/bin/sh
# Build and test the proxy inside a golang container; binaries land in ./dist
# Usage: ./build.sh [all|test|full|ci|build|live]   test/all are fast (skip the slow CLI tests); full/ci run everything, as CI does    (Docker is the only requirement; Go is not needed locally)
#   live = opt-in smoke test against the real providers; needs OPENAI_API_KEY and/or ANTHROPIC_API_KEY in the environment.
set -eu
here="$(cd "$(dirname "$0")" && pwd)"
envargs=""
if [ "${1:-all}" = "live" ]; then
  for v in OPENAI_API_KEY ANTHROPIC_API_KEY LIVE_OPENAI_MODEL LIVE_ANTHROPIC_MODEL; do
    eval "val=\${$v:-}"
    [ -n "$val" ] && envargs="$envargs -e $v"
  done
fi
# shellcheck disable=SC2086
exec docker run --rm $envargs \
  -v "$here:/src" \
  -v tep-go-mod:/go/pkg/mod -v tep-go-build:/root/.cache/go-build \
  -w /src "${GO_IMAGE:-golang:1.22}" sh -c "tr -d '\015' < scripts/in-container.sh | sh -s -- ${1:-all}"
