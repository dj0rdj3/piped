#!/bin/sh
set -eu

case "${0##*/}" in
  sudo) exec "$@" ;;
  uname) printf '%s\n' "$PIPED_TEST_ARCH" ;;
  curl)
    download() {
      url=$1
      case "$url" in
        https://raw.githubusercontent.com/dj0rdj3/piped/main/compose.yaml)
          [ "$PIPED_TEST_MODE" != download-failure ] || return 22
          cat "$PIPED_TEST_COMPOSE" > "$output"
          ;;
        https://github.com/dj0rdj3/piped/releases/download/v1.0.0/piped-amd64 | \
          https://github.com/dj0rdj3/piped/releases/download/v1.0.0/piped-arm64)
          [ "$PIPED_TEST_MODE" != download-failure ] || return 22
          umask 077
          cat "$PIPED_TEST_BINARY" > "$output"
          printf '%s\n' "$url" > "$PIPED_TEST_DOWNLOAD_URL"
          ;;
        https://github.com/dj0rdj3/piped/releases/download/v1.0.0/SHA256SUMS)
          [ "$PIPED_TEST_MODE" != manifest-failure ] || return 22
          if [ -n "$output" ]; then
            printf '%s  piped-amd64\n%s  piped-arm64\n' "$PIPED_TEST_HASH" "$PIPED_TEST_HASH" > "$output"
          else
            printf '%s  piped-amd64\n%s  piped-arm64\n' "$PIPED_TEST_HASH" "$PIPED_TEST_HASH"
          fi
          ;;
        *) return 22 ;;
      esac
    }
    output=
    remote_name=false
    while [ "$#" -gt 0 ]; do
      case "$1" in
        -o)
          output=$2
          shift
          ;;
        -O) remote_name=true ;;
        https://*)
          if [ "$remote_name" = true ]; then output=${1##*/}; fi
          download "$1"
          output=
          remote_name=false
          ;;
      esac
      shift
    done
    ;;
  *) exit 1 ;;
esac
