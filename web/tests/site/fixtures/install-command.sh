#!/bin/sh
set -eu

case "${0##*/}" in
  sudo) exec "$@" ;;
  uname) printf '%s\n' "$PIPED_TEST_ARCH" ;;
  curl)
    output=
    url=
    while [ "$#" -gt 0 ]; do
      case "$1" in
        -o)
          output=$2
          shift
          ;;
        https://*) url=$1 ;;
      esac
      shift
    done
    case "$url" in
      https://github.com/dj0rdj3/piped/releases/download/v1.0.0-beta6/piped-amd64 | \
        https://github.com/dj0rdj3/piped/releases/download/v1.0.0-beta6/piped-arm64)
        [ "$PIPED_TEST_MODE" != download-failure ] || exit 22
        umask 077
        cat "$PIPED_TEST_BINARY" > "$output"
        printf '%s\n' "$url" > "$PIPED_TEST_DOWNLOAD_URL"
        ;;
      https://github.com/dj0rdj3/piped/releases/download/v1.0.0-beta6/SHA256SUMS)
        [ "$PIPED_TEST_MODE" != manifest-failure ] || exit 22
        printf '%s  piped-amd64\n%s  piped-arm64\n' "$PIPED_TEST_HASH" "$PIPED_TEST_HASH"
        ;;
      *) exit 22 ;;
    esac
    ;;
  *) exit 1 ;;
esac
