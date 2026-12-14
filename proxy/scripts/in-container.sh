#!/bin/sh
# Runs inside the golang container (see build.ps1 / build.sh / Makefile). Usage: in-container.sh [test|build|all|<go args>]
set -eu
cmd="${1:-all}"
git config --global --add safe.directory /src 2>/dev/null || true

# fast: skips the slow CLI tests (-short). full: everything (what CI runs).
do_test() {
  go mod tidy
  go vet ./...
  if [ "${1:-fast}" = "full" ]; then go test -race -count=1 ./...; else go test -race -short -count=1 ./...; fi
}

do_build() {
  mkdir -p dist
  for t in windows/amd64 linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
    os="${t%/*}"; arch="${t#*/}"; ext=""
    [ "$os" = "windows" ] && ext=".exe"
    echo "building dist/tep-proxy-$os-$arch$ext"
    CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags "-s -w" -o "dist/tep-proxy-$os-$arch$ext" ./cmd/tep-proxy
  done
}

case "$cmd" in
  test) do_test fast ;;
  full) do_test full ;;
  build) do_build ;;
  all) do_test fast; do_build ;;
  ci) do_test full; do_build ;;
  live) go test -tags live -count=1 -v ./internal/live/ ;;
  *) shift; go "$cmd" "$@" ;;
esac
