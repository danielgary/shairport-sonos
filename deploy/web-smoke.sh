#!/bin/sh
# Run in an isolated Docker network, never on host networking or real state.
set -eu
test_dir=$(mktemp -d /tmp/bridge-web-smoke.XXXXXX)
bridge_pid=
cleanup() {
  result=$?
  trap - EXIT INT TERM
  if [ -n "$bridge_pid" ]; then
    kill -TERM "$bridge_pid" 2>/dev/null || true
    wait "$bridge_pid" 2>/dev/null || true
  fi
  rm -rf -- "$test_dir"
  exit "$result"
}
trap cleanup EXIT INT TERM
export BRIDGE_UI_LISTEN=0.0.0.0:18080
start() {
  bridge web --state-dir "$test_dir/state" > "$test_dir/bridge.log" 2>&1 &
  bridge_pid=$!
  attempt=0
  until bridge web-status > "$test_dir/health.json" 2>/dev/null; do
    kill -0 "$bridge_pid"
    attempt=$((attempt+1))
    if [ "$attempt" -ge 150 ]; then echo 'web setup liveness timeout' >&2; exit 1; fi
    sleep 0.1
  done
}
stop() {
  children=$(cat /proc/"$bridge_pid"/task/*/children)
  kill -TERM "$bridge_pid"
  wait "$bridge_pid"
  bridge_pid=
  for pid in $children; do test ! -d "/proc/$pid"; done
}
start
stop
start
stop
echo 'PASS: unconfigured web manager is live on a non-loopback listener; restart and SIGTERM exit cleanly. AirPlay and multi-room playback remain separate hardware checks.'
