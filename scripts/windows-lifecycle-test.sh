#!/bin/sh
# Run only in an isolated, disposable runtime container with /workspace mounted.
set -eu
cp /workspace/deploy/windows-run.sh /usr/local/bin/bridge-windows-run
cp /workspace/deploy/windows-stop.sh /usr/local/bin/bridge-windows-stop
cp /workspace/deploy/windows-start.sh /usr/local/bin/bridge-windows-start
cp /workspace/deploy/windows-watch.sh /usr/local/bin/bridge-windows-watch
chmod 0755 /usr/local/bin/bridge-windows-run /usr/local/bin/bridge-windows-stop /usr/local/bin/bridge-windows-start /usr/local/bin/bridge-windows-watch
test_dir=$(mktemp -d /tmp/bridge-windows-test.XXXXXX)
bridge_pid=
watch_pid=
cleanup() {
  result=$?
  trap - EXIT INT TERM
  if [ -n "$bridge_pid" ]; then
    bridge-windows-stop || true
    wait "$bridge_pid" || true
  fi
  if [ -n "$watch_pid" ]; then kill "$watch_pid" 2>/dev/null || true; wait "$watch_pid" 2>/dev/null || true; fi
  if [ -f "$test_dir/bridge-real" ]; then cp "$test_dir/bridge-real" /usr/local/bin/bridge; fi
  if [ "$result" -ne 0 ]; then cat "$test_dir/bridge.log" 2>/dev/null || true; fi
  rm -rf -- "$test_dir"
  exit "$result"
}
trap cleanup EXIT INT TERM
lan_address=$(hostname -I | awk '{print $1}')
cat > "$test_dir/config.yaml" <<EOF
receiver:
  name: Windows lifecycle test
  mode: classic
target:
  uuid: RINCON_SIMULATOR
  bootstrap_ip: 127.0.0.1
network:
  interface: eth0
  lan_address: $lan_address
  audio_port: 18090
  management: 127.0.0.1:18091
runtime:
  state_dir: $test_dir/state
  socket: /run/bridge/receiver.sock
  supervise_receiver: true
EOF
assert_stopped() {
  result=0
  bridge-windows-stop --check || result=$?
  test "$result" -eq 1
}
start() {
  bridge-windows-run "$test_dir/config.yaml" "${1:--}" > "$test_dir/bridge.log" 2>&1 &
  bridge_pid=$!
  attempt=0
  until bridge status --config "$test_dir/config.yaml" > /dev/null 2>&1; do
    kill -0 "$bridge_pid"
    attempt=$((attempt + 1))
    test "$attempt" -lt 150
    sleep 0.1
  done
  bridge-windows-stop --check
  children=$(cat /proc/"$bridge_pid"/task/*/children)
  count=0
  for pid in $children; do count=$((count + 1)); done
  test "$count" -eq 3
}
assert_stopped
start
if bridge-windows-run "$test_dir/config.yaml" > "$test_dir/duplicate.log" 2>&1; then
  echo 'Duplicate launch incorrectly succeeded.' >&2
  exit 1
fi
grep 'already running' "$test_dir/duplicate.log"
bridge-windows-stop
wait "$bridge_pid"
bridge_pid=
for pid in $children; do test ! -d "/proc/$pid"; done
assert_stopped
bridge-windows-stop
# A stale PID that now belongs to another process must never be signalled.
printf '%s 0\n' "$$" > /run/bridge-launch/process
bridge-windows-stop
kill -0 "$$"
# Even a matching start time cannot authorize signalling a different executable.
printf '%s %s\n' "$$" "$(awk '{print $22}' "/proc/$$/stat")" > /run/bridge-launch/process
if bridge-windows-stop; then
  echo 'Foreign executable was accepted.' >&2
  exit 1
fi
kill -0 "$$"
# Stale metadata does not prevent a new launch. Direct TERM also reaches Go.
start
kill -TERM "$bridge_pid"
wait "$bridge_pid"
bridge_pid=
for pid in $children; do test ! -d "/proc/$pid"; done
assert_stopped
cancelled_token=11111111111111111111111111111111
active_token=22222222222222222222222222222222
wrong_token=33333333333333333333333333333333
bridge-windows-stop --token "$cancelled_token"
if bridge-windows-run "$test_dir/config.yaml" "$cancelled_token" > /dev/null 2>&1; then
  echo 'A cancelled launch incorrectly started.' >&2
  exit 1
fi
assert_stopped
start "$active_token"
bridge-windows-stop --token "$wrong_token"
kill -0 "$bridge_pid"
bridge-windows-stop --check
bridge-windows-stop --token "$active_token"
wait "$bridge_pid"
bridge_pid=
for pid in $children; do test ! -d "/proc/$pid"; done
assert_stopped
printf 'not: [valid\n' > "$test_dir/bad-config.yaml"
if bridge-windows-run "$test_dir/bad-config.yaml" > /dev/null 2>&1; then
  echo 'Invalid configuration incorrectly succeeded.' >&2
  exit 1
fi
assert_stopped
detached_token=44444444444444444444444444444444
bridge-windows-start "$test_dir/config.yaml" "$detached_token"
attempt=0
until bridge status --config "$test_dir/config.yaml" > /dev/null 2>&1; do
  attempt=$((attempt + 1))
  test "$attempt" -lt 150
  sleep 0.1
done
bridge_pid=$(awk '{print $1}' /run/bridge-launch/process)
children=$(cat /proc/"$bridge_pid"/task/*/children)
bridge-windows-watch "$detached_token" > "$test_dir/watch.log" 2>&1 &
watch_pid=$!
sleep 0.2
kill -TERM "$watch_pid"
if wait "$watch_pid"; then echo 'Terminated watcher incorrectly succeeded.' >&2; exit 1; fi
watch_pid=
# The terminal watcher is gone, while Go and all receiver children remain ready.
bridge status --config "$test_dir/config.yaml" > /dev/null
bridge-windows-stop --check
for pid in $children; do test -d "/proc/$pid"; done
bridge-windows-watch "$detached_token" > "$test_dir/watch.log" 2>&1 &
watch_pid=$!
bridge-windows-stop --token "$detached_token"
wait "$watch_pid"
watch_pid=
bridge_pid=
for pid in $children; do test ! -d "/proc/$pid"; done
assert_stopped
failed_token=55555555555555555555555555555555
bridge-windows-start "$test_dir/bad-config.yaml" "$failed_token"
if bridge-windows-watch "$failed_token" > /dev/null 2>&1; then
  echo 'Detached launch failure incorrectly succeeded.' >&2
  exit 1
fi
assert_stopped

# A copied shell ELF preserves /proc/PID/exe == /usr/local/bin/bridge, so the
# real stop guard is exercised while this fake web program uses no network.
cp /usr/local/bin/bridge "$test_dir/bridge-real"
cp /bin/sh /usr/local/bin/bridge
cat > "$test_dir/web" <<'EOF'
set -eu
[ "$#" -eq 4 ] && [ "$1" = --state-dir ] && [ "$3" = --listen ]
[ "$4" = 127.0.0.1:18080 ]
state=$2
[ -d "$state" ]
[ "$BRIDGE_DISCOVERY_SEEDS" = "$state/windows-discovery-seeds.json" ]
printf '%s\n' "$BRIDGE_DISCOVERY_SEEDS" > "$state/seeds-path"
child_pid=
finish() {
  trap - TERM INT
  if [ -n "$child_pid" ]; then kill "$child_pid" 2>/dev/null || true; wait "$child_pid" 2>/dev/null || true; fi
  printf 'stopped\n' > "$state/stopped"
  exit 0
}
trap finish TERM INT
sleep 600 &
child_pid=$!
printf '%s\n' "$child_pid" > "$state/child"
printf 'ready\n' > "$state/ready"
wait "$child_pid"
EOF
cd "$test_dir"
expect_usage_error() {
  result=0
  "$@" > "$test_dir/usage.log" 2>&1 || result=$?
  test "$result" -eq 2
}
await_web() {
  attempt=0
  while [ ! -f "$1/ready" ]; do
    attempt=$((attempt + 1))
    test "$attempt" -lt 50
    sleep 0.1
  done
  test "$(cat "$1/seeds-path")" = "$1/windows-discovery-seeds.json"
  bridge-windows-stop --check
}
web_token=66666666666666666666666666666666
web_detached_token=77777777777777777777777777777777
web_cancelled_token=88888888888888888888888888888888
web_invalid_token=99999999999999999999999999999999
expect_usage_error bridge-windows-run "$test_dir/config.yaml" - invalid
expect_usage_error bridge-windows-start "$test_dir/config.yaml" "$web_invalid_token" invalid
test ! -d "/run/bridge-launch/session-$web_invalid_token"
expect_usage_error bridge-windows-run relative-state - web
expect_usage_error bridge-windows-start relative-state "$web_invalid_token" web
expect_usage_error bridge-windows-run "$test_dir/config.yaml" - web
expect_usage_error bridge-windows-start "$test_dir/config.yaml" "$web_invalid_token" web
assert_stopped

bridge-windows-stop --token "$web_cancelled_token"
if bridge-windows-run "$test_dir/cancelled web state" "$web_cancelled_token" web > /dev/null 2>&1; then
  echo 'Cancelled web launch incorrectly started.' >&2
  exit 1
fi
test ! -d "$test_dir/cancelled web state"

web_state="$test_dir/web state"
BRIDGE_DISCOVERY_SEEDS=/incorrect/inherited/path bridge-windows-run "$web_state" "$web_token" web > "$test_dir/bridge.log" 2>&1 &
bridge_pid=$!
await_web "$web_state"
web_child=$(cat "$web_state/child")
if bridge-windows-run "$test_dir/duplicate web state" - web > "$test_dir/duplicate.log" 2>&1; then
  echo 'Duplicate web launch incorrectly succeeded.' >&2
  exit 1
fi
test ! -d "$test_dir/duplicate web state"
grep 'already running' "$test_dir/duplicate.log"
bridge-windows-stop --token "$wrong_token"
kill -0 "$bridge_pid"
bridge-windows-stop --token "$web_token"
wait "$bridge_pid"
bridge_pid=
test -f "$web_state/stopped"
test ! -d "/proc/$web_child"
assert_stopped

web_state="$test_dir/detached web state"
bridge-windows-start "$web_state" "$web_detached_token" web
await_web "$web_state"
bridge_pid=$(awk '{print $1}' /run/bridge-launch/process)
web_child=$(cat "$web_state/child")
bridge-windows-watch "$web_detached_token" > "$test_dir/watch.log" 2>&1 &
watch_pid=$!
sleep 0.2
kill -TERM "$watch_pid"
if wait "$watch_pid"; then echo 'Terminated web watcher incorrectly succeeded.' >&2; exit 1; fi
watch_pid=
kill -0 "$bridge_pid"
kill -0 "$web_child"
bridge-windows-stop --check
bridge-windows-watch "$web_detached_token" > "$test_dir/watch.log" 2>&1 &
watch_pid=$!
bridge-windows-stop --token "$web_detached_token"
wait "$watch_pid"
watch_pid=
bridge_pid=
test -f "$web_state/stopped"
test ! -d "/proc/$web_child"
assert_stopped
echo 'PASS: Windows run/web lifecycle lock, duplicate rejection, graceful stop, child reaping, stale PID safety, executable verification, restart, early cancellation, launch token ownership, detached watcher shutdown, web state/seed paths and invalid mode rejection. Tested in an isolated Linux container; WSL networking and audible playback require separate validation.'
