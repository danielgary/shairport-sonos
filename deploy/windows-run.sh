#!/bin/sh
# Dedicated WSL distro entry point. The bridge itself supervises its children.
set -eu
if [ "$#" -lt 1 ] || [ "$#" -gt 3 ]; then
  echo 'usage: bridge-windows-run CONFIG_OR_STATE [32-character-hex-token|-] [run|web]' >&2
  exit 2
fi
token=${2:--}
mode=${3:-run}
case "$mode" in run|web) ;; *) echo 'Invalid launch mode; expected run or web.' >&2; exit 2 ;; esac
if [ "$token" != - ]; then
  case "$token" in *[!0-9a-f]*) echo 'Invalid launch token.' >&2; exit 2 ;; esac
  [ "${#token}" -eq 32 ] || { echo 'Invalid launch token.' >&2; exit 2; }
fi
case "$mode" in
  run)
    [ -r "$1" ] || { echo "Configuration is not readable: $1" >&2; exit 2; }
    ;;
  web)
    case "$1" in /*) ;; *) echo 'Web state directory must be an absolute path.' >&2; exit 2 ;; esac
    if [ -e "$1" ] && [ ! -d "$1" ]; then
      echo "Web state path is not a directory: $1" >&2
      exit 2
    fi
    ;;
esac
umask 077
mkdir -p /run/bridge-launch
# Never unlink this lock file: a replaced inode could permit two launches.
exec 9>/run/bridge-launch/lock
if ! flock -n 9; then
  echo 'The bridge is already running in this WSL distro. Stop that launch first.' >&2
  exit 1
fi
cancelled() { [ "$token" != - ] && [ -f "/run/bridge-launch/cancel-$token" ]; }
if cancelled; then
  echo 'This launch was cancelled before the receiver started.' >&2
  exit 1
fi
if [ "$mode" = web ]; then
  mkdir -p "$1"
  export BRIDGE_DISCOVERY_SEEDS="$1/windows-discovery-seeds.json"
fi
# WSL mounts a fresh /run; directories from the exported image may be hidden.
mkdir -p /run/bridge /run/dbus
chmod 0755 /run/bridge /run/dbus
if [ ! -d /run/avahi-daemon ]; then
  mkdir /run/avahi-daemon
  chown avahi:avahi /run/avahi-daemon
  chmod 0770 /run/avahi-daemon
fi
# exec preserves PID, start time and the lock descriptor. Old metadata after a
# crash is harmless because flock is released by the kernel, not a cleanup trap.
start_time=$(awk '{print $22}' "/proc/$$/stat")
printf '%s %s %s\n' "$$" "$start_time" "$token" > /run/bridge-launch/process.tmp
mv /run/bridge-launch/process.tmp /run/bridge-launch/process
# A stop between the first check and publication of our PID must also win.
# After publication, stop can verify this token and wait for exec before TERM.
if cancelled; then
  echo 'This launch was cancelled before the receiver started.' >&2
  exit 1
fi
if [ "$mode" = web ]; then
  exec /usr/local/bin/bridge web --state-dir "$1" --listen 127.0.0.1:18080
fi
exec /usr/local/bin/bridge run --config "$1"
