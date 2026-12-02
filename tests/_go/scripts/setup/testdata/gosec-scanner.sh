#!/bin/sh
set -eu
[ "$CGO_ENABLED" = 0 ]
[ "${GOSEC_AI_API_KEY+x}${GOSEC_AI_PROVIDER+x}${GOSEC_AI_BASE_URL+x}" = '' ]
profile=production
if [ "${GOOS-}" = wasip1 ]; then
  [ "$GOARCH" = wasm ]
  profile=wasi
fi
output=
for argument do
  case "$argument" in
    -tags=development) profile=development ;;
    -out=*) output=${argument#-out=} ;;
  esac
done
[ -n "$output" ]
printf '%s|%s\n' "$profile" "$*" >> "$GOSEC_TEST_LOG"
printf '{"profile":"%s"}\n' "$profile" > "$output"
if [ "$GOSEC_TEST_MODE" = "failure-$profile" ]; then
  exit 1
fi
