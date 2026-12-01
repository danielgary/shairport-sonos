#!/bin/sh
# Run in an isolated Docker network with the final image, never on host networking.
set -eu
test_dir=$(mktemp -d /tmp/bridge-supervisor.XXXXXX)
state_dir=${SMOKE_STATE_DIR:-$test_dir/state}
previous_identity=
if [ -f "$state_dir/identity.json" ]; then previous_identity=$(cat "$state_dir/identity.json"); fi
bridge_pid=
cleanup() {
  result=$?
  trap - EXIT INT TERM
  if [ -n "$bridge_pid" ]; then kill "$bridge_pid" 2>/dev/null || true; wait "$bridge_pid" 2>/dev/null || true; fi
  if [ "$result" -ne 0 ]; then cat "$test_dir/bridge.log" 2>/dev/null || true; fi
  rm -rf -- "$test_dir"
  exit "$result"
}
trap cleanup EXIT INT TERM
lan_address=$(hostname -I | awk '{print $1}')
cat > "$test_dir/config.yaml" <<EOF
receiver:
  name: Isolated supervisor test
  mode: classic
  latency_offset_seconds: -1.0
target:
  uuid: RINCON_SIMULATOR
  bootstrap_ip: 127.0.0.1
network:
  interface: eth0
  lan_address: $lan_address
  audio_port: 18090
  management: 127.0.0.1:18091
runtime:
  state_dir: $state_dir
  socket: /run/bridge/receiver.sock
  supervise_receiver: true
EOF
start() {
  bridge run --config "$test_dir/config.yaml" > "$test_dir/bridge.log" 2>&1 &
  bridge_pid=$!
  attempt=0
  until bridge status --config "$test_dir/config.yaml" > "$test_dir/status.json" 2>/dev/null; do
    kill -0 "$bridge_pid"
    attempt=$((attempt+1))
    if [ "$attempt" -ge 150 ]; then echo 'service readiness timeout' >&2; exit 1; fi
    sleep 0.1
  done
  children=$(cat /proc/"$bridge_pid"/task/*/children)
  count=0
  receiver_pid=
  for pid in $children; do
    count=$((count+1))
    if [ "$(cat "/proc/$pid/comm")" = shairport-sync ]; then receiver_pid=$pid; fi
  done
  test "$count" -eq 3
  test -n "$receiver_pid"
}
assert_reaped() {
  for pid in $children; do test ! -d "/proc/$pid"; done
}
start
grep -F 'audio_backend_latency_offset_in_seconds = -1.000000' /run/bridge/shairport-sync.conf
identity=$(cat "$state_dir/identity.json")
if [ -n "$previous_identity" ]; then test "$previous_identity" = "$identity"; fi
DBUS_SYSTEM_BUS_ADDRESS=unix:path=/run/bridge/dbus.sock dbus-send --system --print-reply \
  --dest=org.freedesktop.Avahi / org.freedesktop.Avahi.Server.GetState | grep 'int32 2'
if [ -n "${MDNS_TEST_OBSERVER_BUS:-}" ]; then
  # This bus belongs to the independent test peer, not the bridge's daemon.
  # Its resolver must obtain the service and forward address over multicast.
  attempt=0
  while :; do
    DBUS_SYSTEM_BUS_ADDRESS=$MDNS_TEST_OBSERVER_BUS timeout 5 avahi-browse -rtpk _raop._tcp > "$test_dir/browse.txt" || true
    if awk -F ';' -v ip="$lan_address" '$1=="=" && $2=="eth0" && $3=="IPv4" && $5=="_raop._tcp" && $7 ~ /^shairport-/ && $8==ip && $9==5000 {found=1} END {exit !found}' "$test_dir/browse.txt"; then break; fi
    attempt=$((attempt+1))
    if [ "$attempt" -ge 5 ]; then cat "$test_dir/browse.txt"; exit 1; fi
  done
  DBUS_SYSTEM_BUS_ADDRESS=$MDNS_TEST_OBSERVER_BUS timeout 5 avahi-resolve-address "$lan_address" | grep -F 'synthetic-mdns-peer.local'
  echo 'PASS: independent responder resolves the AirPlay service to the intended IPv4/port; original reverse hostname remains intact.'
fi
kill -TERM "$bridge_pid"
wait "$bridge_pid"
bridge_pid=
grep -F 'bridge receiver: RTSP connection accepted.' "$test_dir/bridge.log"
grep -F 'bridge receiver: RTSP connection closed.' "$test_dir/bridge.log"
assert_reaped
start
test "$identity" = "$(cat "$state_dir/identity.json")"
kill -KILL "$receiver_pid"
if wait "$bridge_pid"; then echo 'required child failure incorrectly reported success' >&2; exit 1; fi
bridge_pid=
assert_reaped
echo 'PASS: private D-Bus, Avahi and patched Shairport ready with no capabilities; SIGTERM reaps children; identity persists across process restart; required child failure exits service. Source discovery and audible playback remain unverified.'
