#!/bin/sh
# Keep installation inside functions so a truncated streamed script cannot install.
set -eu

fail() {
  printf 'Piped installer: %s\n' "$*" >&2
  exit 1
}

usage() {
  cat <<'HELP'
Usage: sh install.sh [options]

Download and verify an official Linux binary, then install it without overwriting
an existing executable. Existing configuration and data are never changed.

  --version VERSION          Release to install (default: v1.1.0).
  --bin-directory DIRECTORY  Executable directory (default: /usr/local/bin).
  --data-directory DIRECTORY Private data directory (default: /var/lib/piped).
  -h, --help                 Show this help.

Run as your normal user. System directories may require sudo or doas.
HELP
}

publish_binary() {
  "$@" sh -s -- "$download" "$expected" "$bin_directory" "$data_directory" "$owner" <<'PUBLISH'
set -eu
download=$1
expected=$2
bin_directory=$3
data_directory=$4
owner=$5
stage=
created_data=false
create_bin=false
if [ ! -e "$bin_directory" ]; then
  create_bin=true
fi
cleanup() {
  status=$?
  if [ -n "$stage" ]; then rm -f "$stage"; fi
  if [ "$status" -ne 0 ] && [ "$created_data" = true ]; then
    rmdir "$data_directory" 2>/dev/null || :
  fi
}
trap cleanup 0
trap 'exit 1' HUP INT TERM
# A privileged copy must not traverse directories another account can replace.
if [ "$(id -u)" -eq 0 ]; then
  for directory in "$bin_directory" "$(dirname "$data_directory")"; do
    while :; do
      if [ -L "$directory" ]; then
        printf '%s\n' 'Piped installer: privileged paths cannot traverse symlinks.' >&2
        exit 1
      fi
      if [ -e "$directory" ]; then
        attributes=$(stat -c '%u %a' "$directory")
        directory_owner=${attributes%% *}
        mode=${attributes#* }
        if [ "$directory_owner" != 0 ] || { [ "$((0$mode & 0022))" -ne 0 ] && [ "$((0$mode & 01000))" -eq 0 ]; }; then
          printf '%s\n' 'Piped installer: privileged parent directories must be owned by root and protected from other users.' >&2
          exit 1
        fi
      fi
      [ "$directory" != / ] || break
      directory=$(dirname "$directory")
    done
  done
fi
if [ -L "$bin_directory" ] || [ -L "$data_directory" ]; then
  printf '%s\n' 'Piped installer: installation directories cannot be symlinks.' >&2
  exit 1
fi
if [ "$create_bin" = true ]; then
  mkdir -m 755 "$bin_directory"
elif [ ! -d "$bin_directory" ]; then
  printf '%s\n' 'Piped installer: executable path is not a directory.' >&2
  exit 1
fi
target=$bin_directory/piped
if [ -e "$target" ] || [ -L "$target" ]; then
  printf '%s\n' 'Piped installer: executable already exists; use the update guide.' >&2
  exit 1
fi
stage=$(mktemp "$bin_directory/.piped-install.XXXXXXXX")
cp "$download" "$stage"
actual=$(sha256sum "$stage")
actual=${actual%% *}
if [ "$actual" != "$expected" ]; then
  printf '%s\n' 'Piped installer: staged binary checksum does not match.' >&2
  exit 1
fi
chmod 755 "$stage"
if [ ! -e "$data_directory" ]; then
  mkdir -m 700 "$data_directory"
  created_data=true
  chown "$owner" "$data_directory"
elif [ ! -d "$data_directory" ]; then
  printf '%s\n' 'Piped installer: data path is not a directory.' >&2
  exit 1
fi
# Hard-link publication fails atomically if another installer wins the name.
ln -T "$stage" "$target"
PUBLISH
}

main() (
  version=v1.1.0
  bin_directory=/usr/local/bin
  data_directory=/var/lib/piped
  while [ "$#" -gt 0 ]; do
    case "$1" in
      -h | --help) usage; exit 0 ;;
      --version | --bin-directory | --data-directory)
        [ "$#" -ge 2 ] || fail "Missing value for $1."
        case "$1" in
          --version) version=$2 ;;
          --bin-directory) bin_directory=$2 ;;
          --data-directory) data_directory=$2 ;;
        esac
        shift 2
        ;;
      *) fail "Unknown option: $1." ;;
    esac
  done
  for tool in uname curl sha256sum awk grep tr mktemp wc id mkdir dirname stat cp chmod chown ln rm rmdir; do
    command -v "$tool" >/dev/null 2>&1 || fail "Install $tool with your distribution's package manager first."
  done
  [ "$(uname -s)" = Linux ] || fail 'Only Linux is supported.'
  case "$(uname -m)" in
    x86_64 | amd64) architecture=amd64 ;;
    aarch64 | arm64) architecture=arm64 ;;
    *) fail 'Only x86_64 and ARM64 release binaries are available.' ;;
  esac
  [ "${#version}" -le 128 ] || fail 'Release tag is too long.'
  if ! printf '%s\n' "$version" | LC_ALL=C grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$'; then
    fail 'Use a release tag such as v1.0.0 or v1.1.0-beta1.'
  fi
  for directory in "$bin_directory" "$data_directory"; do
    case "$directory" in
      /*) ;;
      *) fail 'Installation directories must be absolute paths.' ;;
    esac
    case "$directory" in
      *\\* | */../* | */.. | */./* | */. | */) fail 'Use a directory path without traversal, backslashes, or a trailing slash.' ;;
    esac
    if [ "$directory" != "$(printf '%s' "$directory" | LC_ALL=C tr -d '\000-\037\177')" ]; then
      fail 'Installation paths cannot contain control characters.'
    fi
    [ ! -L "$directory" ] || fail 'Installation directories cannot be symlinks.'
  done
  target=$bin_directory/piped
  if [ -e "$target" ] || [ -L "$target" ]; then
    fail 'Executable already exists; use the update guide.'
  fi
  owner=$(id -u):$(id -g)
  umask 077
  temporary=$(mktemp -d "${TMPDIR:-/tmp}/piped-install.XXXXXXXX")
  trap 'rm -rf "$temporary"' 0
  trap 'exit 1' HUP INT TERM
  asset=piped-$architecture
  base=https://github.com/dj0rdj3/piped/releases/download/$version
  printf 'Downloading Piped %s (%s).\n' "$version" "$architecture"
  # File-size limits also bound older curl versions that only check Content-Length.
  (ulimit -f 2048; curl -q -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 15 --max-time 60 --max-filesize 1048576 -o "$temporary/SHA256SUMS" "$base/SHA256SUMS")
  [ "$(wc -c < "$temporary/SHA256SUMS")" -le 1048576 ] || fail 'Checksum file is too large.'
  expected=$(awk -v asset="$asset" '
    $2 == asset { count++; digest=$1; if (NF != 2) invalid=1 }
    END {
      if (count != 1 || invalid || length(digest) != 64 || digest ~ /[^0-9a-fA-F]/) exit 1
      print tolower(digest)
    }' "$temporary/SHA256SUMS") || fail 'Expected exactly one valid checksum for the selected binary.'
  download=$temporary/$asset
  (ulimit -f 524288; curl -q -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 15 --max-time 300 --max-filesize 268435456 -o "$download" "$base/$asset")
  [ "$(wc -c < "$download")" -le 268435456 ] || fail 'Binary is too large.'
  (cd "$temporary"; printf '%s  %s\n' "$expected" "$asset" | sha256sum -c -) || fail 'Binary checksum does not match.'
  if [ -w "$bin_directory" ] && { [ -d "$data_directory" ] || [ -w "$(dirname "$data_directory")" ]; }; then
    publish_binary
  elif [ "$(id -u)" -eq 0 ]; then
    publish_binary
  elif command -v sudo >/dev/null 2>&1; then
    publish_binary sudo
  elif command -v doas >/dev/null 2>&1; then
    publish_binary doas
  else
    fail 'System installation needs root, sudo, or doas. Choose writable directories or ask an administrator.'
  fi
  printf 'Installed %s at %s.\n' "$version" "$target"
  printf '%s\n' 'Existing configuration and data were left unchanged. Follow the guide to create an account and start Piped.'
)

# Parse the complete installer before starting, including when piped to sh.
{
  main "$@"
  exit
}
