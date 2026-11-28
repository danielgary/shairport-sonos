#!/bin/sh
# Runs entirely against an explicitly configured synthetic renderer. Requires Go,
# FFmpeg, reference FLAC for verbatim mode, and a Linux interface.
# Intended for the Dockerfile test stage.
set -eu
test_dir=$(mktemp -d /tmp/bridge-e2e.XXXXXX)
bridge_pid=
sim_pid=
cleanup() {
  result=$?
  trap - EXIT INT TERM
  if [ -n "$bridge_pid" ]; then kill "$bridge_pid" 2>/dev/null || true; wait "$bridge_pid" 2>/dev/null || true; fi
  if [ -n "$sim_pid" ]; then kill "$sim_pid" 2>/dev/null || true; wait "$sim_pid" 2>/dev/null || true; fi
  if [ "$result" -ne 0 ]; then cat "$test_dir/bridge.log" "$test_dir/sim.log" 2>/dev/null || true; fi
  rm -rf -- "$test_dir"
  exit "$result"
}
trap cleanup EXIT INT TERM
go build -o "$test_dir/bridge" ./cmd/bridge
go build -o "$test_dir/sonos-sim" ./cmd/sonos-sim
lan_address=${E2E_LAN_ADDRESS:-$(hostname -I | awk '{print $1}')}
interface=${E2E_INTERFACE:-eth0}
flac_encoding=${E2E_FLAC_ENCODING:-compressed}
case "$flac_encoding" in compressed|verbatim) ;; *) echo 'Unsupported E2E FLAC encoding' >&2; exit 1 ;; esac
cat > "$test_dir/config.yaml" <<EOF
receiver:
  name: Synthetic test only
  mode: classic
target:
  uuid: RINCON_SIMULATOR
  bootstrap_ip: 127.0.0.1
network:
  interface: $interface
  lan_address: $lan_address
  audio_port: 18090
  management: 127.0.0.1:18091
audio:
  flac_encoding: $flac_encoding
  startup_seconds: 0.5
  pcm_queue_seconds: 4
  encoded_bytes: 4194304
  stall_seconds: 10
runtime:
  state_dir: $test_dir/state
  socket: $test_dir/receiver.sock
  ffmpeg: ffmpeg
  supervise_receiver: false
  recovery_seconds: 5
EOF
"$test_dir/sonos-sim" --listen 127.0.0.1:1400 --fail-action Play --fail-count 1 > "$test_dir/sim.log" 2>&1 &
sim_pid=$!
"$test_dir/sonos-sim" --wait-ready http://127.0.0.1:1400
"$test_dir/bridge" run --config "$test_dir/config.yaml" > "$test_dir/bridge.log" 2>&1 &
bridge_pid=$!
attempt=0
while [ ! -S "$test_dir/receiver.sock" ]; do
  kill -0 "$bridge_pid"
  attempt=$((attempt+1))
  if [ "$attempt" -ge 100 ]; then echo 'IPC listener did not become ready' >&2; exit 1; fi
  sleep 0.1
done
"$test_dir/bridge" synthetic --config "$test_dir/config.yaml" --seconds 5 --confirm-target
"$test_dir/bridge" synthetic --config "$test_dir/config.yaml" --seconds 5 --confirm-target
"$test_dir/sonos-sim" --check-stopped http://127.0.0.1:1400 > "$test_dir/result.json"
cat "$test_dir/result.json"
grep -q '"requests":2' "$test_dir/result.json"
echo "PASS: two synthetic PCM -> IPC -> $flac_encoding FLAC -> HTTP -> simulator sessions, including one failed Play retry and owned Stop. Audible playback remains unverified."
