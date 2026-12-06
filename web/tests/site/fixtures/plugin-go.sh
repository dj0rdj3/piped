#!/bin/sh
set -eu
printf '%s\n' "$1" >> "$PIPED_BUNDLE_CALLS"
case "$1" in
  build)
    [ "$#" = 6 ] && [ "$2" = -buildvcs=false ] && [ "$3" = -trimpath ] && [ "$4" = -o ] || exit 81
    [ "$CGO_ENABLED" = 0 ] && [ "$GOOS" = wasip1 ] && [ "$GOARCH" = wasm ] || exit 82
    case "$6" in
      ./bundled-plugins/alpha) payload=alpha ;;
      ./bundled-plugins/beta) payload=beta ;;
      *) exit 83 ;;
    esac
    [ "${PIPED_BUNDLE_FAIL:-}" != "$payload" ] || exit 17
    printf 'portable WASI package %s\n' "$payload" > "$5"
    ;;
  run)
    [ "$#" = 6 ] && [ "$2" = ./scripts/pack-plugin ] && [ "$3" = -directory ] && [ "$5" = -output ] || exit 84
    cp "$4/backend.wasm" "$6"
    plugin_name=${4##*/}
    [ "$(cat "$4/ui/index.html")" = "view-$plugin_name" ] || exit 86
    plugin_hash=$(sha256sum "$6")
    printf '%s@%s\n' "$plugin_name" "${plugin_hash%% *}"
    ;;
  *) exit 85 ;;
esac
