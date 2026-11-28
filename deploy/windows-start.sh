#!/bin/sh
# Detach the Go supervisor from the Windows terminal/debugger process tree.
set -eu
worker=false
if [ "${1:-}" = --worker ]; then worker=true; shift; fi
if [ "$#" -lt 2 ] || [ "$#" -gt 3 ]; then
  echo 'usage: bridge-windows-start CONFIG_OR_STATE 32-character-hex-token [run|web]' >&2
  exit 2
fi
target=$1
token=$2
mode=${3:-run}
case "$mode" in run|web) ;; *) echo 'Invalid launch mode; expected run or web.' >&2; exit 2 ;; esac
case "$token" in *[!0-9a-f]*) echo 'Invalid launch token.' >&2; exit 2 ;; esac
[ "${#token}" -eq 32 ] || { echo 'Invalid launch token.' >&2; exit 2; }
umask 077
session=/run/bridge-launch/session-$token
if "$worker"; then
  # This wrapper only waits for Go and records its result. Go remains the sole
  # supervisor of D-Bus, Avahi, Shairport and encoder processes.
  printf '%s %s\n' "$$" "$(awk '{print $22}' "/proc/$$/stat")" > "$session/wrapper.tmp"
  mv "$session/wrapper.tmp" "$session/wrapper"
  result=0
  /usr/local/bin/bridge-windows-run "$target" "$token" "$mode" || result=$?
  printf '%s\n' "$result" > "$session/exit.tmp"
  mv "$session/exit.tmp" "$session/exit"
  exit "$result"
fi
case "$mode" in
  run)
    [ -r "$target" ] || { echo "Configuration is not readable: $target" >&2; exit 2; }
    ;;
  web)
    case "$target" in /*) ;; *) echo 'Web state directory must be an absolute path.' >&2; exit 2 ;; esac
    if [ -e "$target" ] && [ ! -d "$target" ]; then
      echo "Web state path is not a directory: $target" >&2
      exit 2
    fi
    ;;
esac
mkdir -p /run/bridge-launch
if ! mkdir "$session"; then
  echo 'This launch token was already used; start a new launch.' >&2
  exit 1
fi
# No inherited terminal, pipes or session ties. Stopping a watcher cannot bypass
# Go's graceful shutdown; bridge-windows-stop sends the verified supervisor TERM.
nohup setsid /usr/local/bin/bridge-windows-start --worker "$target" "$token" "$mode" \
  </dev/null > "$session/log" 2>&1 &
attempt=0
while [ ! -f "$session/wrapper" ]; do
  attempt=$((attempt + 1))
  if [ "$attempt" -ge 30 ]; then
    cat "$session/log" >&2
    /usr/local/bin/bridge-windows-stop --token "$token" >/dev/null || true
    echo 'Detached bridge wrapper did not initialize within 3 seconds.' >&2
    exit 1
  fi
  sleep 0.1
done
