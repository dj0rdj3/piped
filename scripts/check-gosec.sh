#!/bin/sh
set -eu

CDPATH='' cd -- "$(dirname -- "$0")/.."
scan_directory=$(mktemp -d "${TMPDIR:-/tmp}/piped-gosec.XXXXXX")
trap 'rm -rf "$scan_directory"' 0
trap 'exit 1' HUP INT TERM

# Analysis stays local even when the calling shell has optional AI settings.
unset GOSEC_AI_API_KEY GOSEC_AI_PROVIDER GOSEC_AI_BASE_URL
export CGO_ENABLED=0
GOBIN="$scan_directory" go install "github.com/securego/gosec/v2/cmd/gosec@$(cat scripts/gosec.version)"
mkdir -p test-results

if [ "$#" -eq 0 ]; then
  set -- ./bundled-plugins/... ./cmd/... ./internal/... ./pluginapi/... ./web ./scripts/...
fi

scan_status=0
scan() {
  scan_profile=$1
  shift
  "$scan_directory/gosec" -fmt=json -out="$PWD/test-results/gosec-$scan_profile.json" "$@" || scan_status=1
}

scan production "$@"
scan development -tags=development "$@"
GOOS=wasip1 GOARCH=wasm scan wasi ./pluginapi/... ./bundled-plugins/...
exit "$scan_status"
