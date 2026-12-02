#!/bin/sh
set -eu
[ "$CGO_ENABLED" = 0 ]
[ "${GOSEC_AI_API_KEY+x}${GOSEC_AI_PROVIDER+x}${GOSEC_AI_BASE_URL+x}" = '' ]
[ "$1" = install ]
[ "$2" = github.com/securego/gosec/v2/cmd/gosec@v2.30.0 ]
printf '%s\n' "$GOBIN" > "$GOSEC_TEST_DIRECTORY"
if [ "$GOSEC_TEST_MODE" = install-failure ]; then
  exit 17
fi
cp "$GOSEC_TEST_SCANNER" "$GOBIN/gosec"
chmod 700 "$GOBIN/gosec"
