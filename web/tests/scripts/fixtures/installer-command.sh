#!/bin/sh
set -eu
tool=${0##*/}
printf '%s\n' "$tool $*" >> "$PIPED_INSTALL_TEST_CALLS"
case "$tool" in
  uname)
    case "$1" in
      -s) printf '%s\n' "${PIPED_INSTALL_TEST_OS:-Linux}" ;;
      -m) printf '%s\n' "${PIPED_INSTALL_TEST_ARCH:-x86_64}" ;;
    esac
    ;;
  curl)
    [ "$1" = -q ]
    [ "$2" = -fsSL ]
    [ "$3" = --proto ] && [ "$4" = '=https' ]
    [ "$5" = --proto-redir ] && [ "$6" = '=https' ]
    output=
    url=
    while [ "$#" -gt 0 ]; do
      case "$1" in
        -o) output=$2; shift ;;
        https://*) url=$1 ;;
      esac
      shift
    done
    case "$url" in
      https://github.com/dj0rdj3/piped/releases/download/*/SHA256SUMS)
        [ "${PIPED_INSTALL_TEST_FAILURE:-}" != manifest-download ] || exit 22
        ln "$PIPED_INSTALL_TEST_MANIFEST" "$output"
        ;;
      https://github.com/dj0rdj3/piped/releases/download/*/piped-amd64 | \
        https://github.com/dj0rdj3/piped/releases/download/*/piped-arm64)
        [ "${PIPED_INSTALL_TEST_FAILURE:-}" != binary-download ] || exit 22
        ln "$PIPED_INSTALL_TEST_PAYLOAD" "$output"
        ;;
      *) exit 22 ;;
    esac
    ;;
  id)
    if [ "${PIPED_INSTALL_TEST_PRIVILEGED:-}" = 1 ] || [ "${PIPED_INSTALL_TEST_CALLER:-}" = root ]; then
      printf '%s\n' 0
    elif [ "${PIPED_INSTALL_TEST_CALLER:-}" = unprivileged ]; then
      printf '%s\n' 10001
    else
      exec "$PIPED_INSTALL_TEST_REAL/id" "$@"
    fi
    ;;
  sudo | doas)
    export PIPED_INSTALL_TEST_PRIVILEGED=1
    exec "$@"
    ;;
  stat)
    if [ "${PIPED_INSTALL_TEST_RACE_PARENT:-}" = "$3" ] && [ ! -e "$PIPED_INSTALL_TEST_RACE_DIRECTORY" ]; then
      "$PIPED_INSTALL_TEST_REAL/mkdir" -m 777 "$PIPED_INSTALL_TEST_RACE_DIRECTORY"
      printf '%s\n' 'competing directory' > "$PIPED_INSTALL_TEST_RACE_DIRECTORY/keep"
    fi
    if [ "${PIPED_INSTALL_TEST_PRIVILEGED:-}" = 1 ] || [ "${PIPED_INSTALL_TEST_CALLER:-}" = root ]; then
      mode=$("$PIPED_INSTALL_TEST_REAL/stat" -c '%a' "$3")
      if [ "${PIPED_INSTALL_TEST_UNSAFE_OWNER:-}" = "$3" ]; then
        printf '10002 %s\n' "$mode"
      else
        printf '0 %s\n' "$mode"
      fi
    else
      exec "$PIPED_INSTALL_TEST_REAL/stat" "$@"
    fi
    ;;
  chown)
    [ "${PIPED_INSTALL_TEST_FAILURE:-}" != chown ] || exit 1
    if [ "${PIPED_INSTALL_TEST_FAILURE:-}" = directory-owner ] && [ "$2/piped" = "$PIPED_INSTALL_TEST_TARGET" ]; then exit 1; fi
    if [ "${PIPED_INSTALL_TEST_FAILURE:-}" = data-owner ] && [ "$2" = "$PIPED_INSTALL_TEST_DATA" ]; then exit 1; fi
    if [ "${PIPED_INSTALL_TEST_PRIVILEGED:-}" != 1 ] && [ "${PIPED_INSTALL_TEST_CALLER:-}" != root ]; then
      exec "$PIPED_INSTALL_TEST_REAL/chown" "$@"
    fi
    ;;
  cp)
    [ "${PIPED_INSTALL_TEST_FAILURE:-}" != copy ] || exit 1
    "$PIPED_INSTALL_TEST_REAL/cp" "$@"
    if [ "${PIPED_INSTALL_TEST_FAILURE:-}" = tampered-copy ]; then
      printf '%s\n' 'changed after the first verification' > "$2"
    fi
    ;;
  ln)
    destination=
    for argument do
      destination=$argument
    done
    if [ "$destination" = "$PIPED_INSTALL_TEST_LINK" ]; then
      case "${PIPED_INSTALL_TEST_FAILURE:-}" in
        command-link) exit 1 ;;
        command-link-race) printf '%s\n' 'another command' > "$destination" ;;
        command-link-committed) "$PIPED_INSTALL_TEST_REAL/ln" "$@"; exit 1 ;;
      esac
    fi
    if [ "$destination" = "$PIPED_INSTALL_TEST_TARGET" ]; then
      case "${PIPED_INSTALL_TEST_FAILURE:-}" in
        publish-race) printf '%s\n' 'another installation' > "$destination" ;;
        publish-directory-race) mkdir "$destination" ;;
        publish-symlink-race)
          mkdir "$PIPED_INSTALL_TEST_OUTSIDE"
          "$PIPED_INSTALL_TEST_REAL/ln" -s "$PIPED_INSTALL_TEST_OUTSIDE" "$destination"
          ;;
      esac
    fi
    exec "$PIPED_INSTALL_TEST_REAL/ln" "$@"
    ;;
  mktemp)
    if [ "${PIPED_INSTALL_TEST_FAILURE:-}" = temporary ]; then exit 1; fi
    if [ "${PIPED_INSTALL_TEST_FAILURE:-}" = stage ] && [ "$1" != -d ]; then exit 1; fi
    exec "$PIPED_INSTALL_TEST_REAL/mktemp" "$@"
    ;;
  chmod)
    [ "${PIPED_INSTALL_TEST_FAILURE:-}" != chmod ] || exit 1
    if [ "${PIPED_INSTALL_TEST_FAILURE:-}" = directory-mode ] && [ "$2/piped" = "$PIPED_INSTALL_TEST_TARGET" ]; then exit 1; fi
    exec "$PIPED_INSTALL_TEST_REAL/chmod" "$@"
    ;;
  *) exec "$PIPED_INSTALL_TEST_REAL/$tool" "$@" ;;
esac
