#!/bin/sh
# Stop only the bridge launched by bridge-windows-run in this dedicated distro.
set -eu
if [ "${1:-}" = --check ] && [ "$#" -eq 1 ]; then
  [ -d /run/bridge-launch ] || exit 1
  exec 9>/run/bridge-launch/lock
  if flock -n 9; then exit 1; else result=$?; fi
  [ "$result" -eq 1 ] && exit 0
  exit 2
fi
requested_token=
if [ "${1:-}" = --token ] && [ "$#" -eq 2 ]; then
  requested_token=$2
  case "$requested_token" in *[!0-9a-f]*) echo 'Invalid launch token.' >&2; exit 2 ;; esac
  [ "${#requested_token}" -eq 32 ] || { echo 'Invalid launch token.' >&2; exit 2; }
  umask 077
  mkdir -p /run/bridge-launch
  # Persist cancellation even when Windows is still preparing this launch.
  : > "/run/bridge-launch/cancel-$requested_token"
elif [ "$#" -ne 0 ]; then
  echo 'usage: bridge-windows-stop [--check | --token 32-character-hex-token]' >&2
  exit 2
fi
record=/run/bridge-launch/process
if [ ! -f "$record" ]; then
  echo 'No Windows bridge launch is recorded.'
  exit 0
fi
read -r pid start_time token extra < "$record" || exit 1
if [ -n "$requested_token" ] && [ "$token" != "$requested_token" ]; then
  echo 'This launch has no running receiver to stop.'
  exit 0
fi
if [ -n "$extra" ]; then
  echo 'Invalid bridge launch record; refusing to signal a process.' >&2
  exit 1
fi
case "$pid:$start_time:$extra" in
  *[!0-9:]*|::*|:*|*::*) echo 'Invalid bridge launch record; refusing to signal a process.' >&2; exit 1 ;;
esac
same_process() {
  [ -r "/proc/$pid/stat" ] || return 1
  current=$(awk '{print $22}' "/proc/$pid/stat" 2>/dev/null) || return 1
  [ "$current" = "$start_time" ]
}
running() {
  same_process || return 1
  state=$(awk '{print $3}' "/proc/$pid/stat" 2>/dev/null) || return 1
  [ "$state" != Z ]
}
if ! running; then
  echo 'The recorded bridge launch has already exited.'
  exit 0
fi
# A stop immediately after startup may see the shell before exec. Wait briefly
# for the verified executable; never signal an unrelated process or WSL itself.
attempt=0
while [ "$(readlink "/proc/$pid/exe" 2>/dev/null || true)" != /usr/local/bin/bridge ]; do
  if ! running; then exit 0; fi
  attempt=$((attempt + 1))
  if [ "$attempt" -ge 30 ]; then
    echo 'Recorded process is not the bridge executable; refusing to signal it.' >&2
    exit 1
  fi
  sleep 0.1
done
same_process || exit 0
kill -TERM "$pid" 2>/dev/null || { running && exit 1; exit 0; }
attempt=0
while running; do
  attempt=$((attempt + 1))
  if [ "$attempt" -ge 170 ]; then
    echo 'Bridge did not stop within 17 seconds; inspect its logs. No other WSL processes were stopped.' >&2
    exit 1
  fi
  sleep 0.1
done
echo 'Bridge stopped.'
