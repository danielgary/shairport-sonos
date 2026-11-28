#!/bin/sh
# Watch one detached launch. This process never signals the bridge itself.
set -eu
if [ "$#" -ne 1 ]; then
  echo 'usage: bridge-windows-watch 32-character-hex-token' >&2
  exit 2
fi
token=$1
case "$token" in *[!0-9a-f]*) echo 'Invalid launch token.' >&2; exit 2 ;; esac
[ "${#token}" -eq 32 ] || { echo 'Invalid launch token.' >&2; exit 2; }
session=/run/bridge-launch/session-$token
if [ ! -r "$session/wrapper" ]; then
  echo 'This launch has no detached wrapper record.' >&2
  exit 1
fi
read -r pid start_time extra < "$session/wrapper"
case "$pid:$start_time:$extra" in
  *[!0-9:]*|::*|:*|*::*) echo 'Invalid wrapper record.' >&2; exit 1 ;;
esac
[ -z "$extra" ] || { echo 'Invalid wrapper record.' >&2; exit 1; }
wrapper_running() {
  [ -r "/proc/$pid/stat" ] || return 1
  current=$(awk '{print $22}' "/proc/$pid/stat" 2>/dev/null) || return 1
  [ "$current" = "$start_time" ] || return 1
  state=$(awk '{print $3}' "/proc/$pid/stat" 2>/dev/null) || return 1
  [ "$state" != Z ]
}
tail_pid=
cleanup() {
  if [ -n "$tail_pid" ]; then
    kill "$tail_pid" 2>/dev/null || true
    wait "$tail_pid" 2>/dev/null || true
  fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP
if wrapper_running; then
  tail --pid="$pid" --sleep-interval=0.1 -n +1 -f "$session/log" &
  tail_pid=$!
  while wrapper_running && [ ! -f "$session/exit" ]; do sleep 0.2; done
  # Give tail its normal EOF pass. PID reuse or a zombie must not hang a watcher.
  attempt=0
  while kill -0 "$tail_pid" 2>/dev/null; do
    attempt=$((attempt + 1))
    [ "$attempt" -lt 10 ] || break
    sleep 0.1
  done
  cleanup
  tail_pid=
else
  cat "$session/log"
fi
if [ ! -r "$session/exit" ]; then
  echo 'Detached bridge wrapper exited without recording a result; inspect its log.' >&2
  exit 1
fi
read -r result extra < "$session/exit"
case "$result" in ''|*[!0-9]*) echo 'Invalid wrapper exit code.' >&2; exit 1 ;; esac
[ -z "$extra" ] && [ "$result" -le 255 ] || { echo 'Invalid wrapper exit code.' >&2; exit 1; }
exit "$result"
