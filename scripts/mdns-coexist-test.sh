#!/bin/sh
# Real Avahi coexistence regression, isolated from the physical LAN.
set -eu
image=${1:-shairport-sonos:mdns-coexist-20261201}
web_image=${2:-shairport-sonos:mdns-coexist-test}
repo=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
test_dir=$(mktemp -d)
if command -v cygpath >/dev/null 2>&1; then
  repo=$(cygpath -m "$repo")
  test_dir=$(cygpath -m "$test_dir")
  export MSYS_NO_PATHCONV=1
fi
network=bridge-mdns-test-$$
peer=$network-peer
probe=$network-probe
cleanup() {
  result=$?
  trap - EXIT INT TERM
  docker rm -f "$probe" "$peer" >/dev/null 2>&1 || true
  docker network rm "$network" >/dev/null 2>&1 || true
  rm -rf -- "$test_dir"
  exit "$result"
}
trap cleanup EXIT INT TERM
cat > "$test_dir/peer.conf" <<'EOF'
[server]
host-name=synthetic-mdns-peer
use-ipv4=yes
use-ipv6=no
enable-dbus=yes
allow-interfaces=eth0
disallow-other-stacks=no
[wide-area]
enable-wide-area=no
[publish]
publish-aaaa-on-ipv4=no
EOF
docker network create --internal "$network" >/dev/null
mkdir "$test_dir/peer-run"
# The root process has all capabilities dropped, including DAC_OVERRIDE. Let it
# create the test bus in a runner-owned bind mount. The parent stays private.
chmod 0777 "$test_dir/peer-run"
docker run -d --name "$peer" --network "$network" --cap-drop ALL --group-add avahi \
  --security-opt no-new-privileges:true \
  -e DBUS_SYSTEM_BUS_ADDRESS=unix:path=/run/bridge/dbus.sock \
  --mount "type=bind,source=$test_dir/peer-run,target=/run/bridge" \
  --mount "type=bind,source=$test_dir/peer.conf,target=/peer.conf,readonly" \
  --entrypoint sh "$image" -c 'dbus-daemon --config-file=/etc/bridge/dbus.conf --fork && exec avahi-daemon --no-drop-root --no-chroot --file=/peer.conf' >/dev/null
attempt=0
until docker logs "$peer" 2>&1 | grep -q 'Server startup complete'; do
  if [ "$(docker inspect --format '{{.State.Running}}' "$peer")" != true ]; then docker logs "$peer"; exit 1; fi
  attempt=$((attempt+1))
  if [ "$attempt" -ge 100 ]; then docker logs "$peer"; exit 1; fi
  sleep 0.1
done
# Sharing only the peer's network namespace reproduces a host-port conflict.
# PID, filesystem and D-Bus namespaces remain separate.
if docker run --rm --name "$probe" --network "container:$peer" --cap-drop ALL --group-add avahi \
  --security-opt no-new-privileges:true --tmpfs /run/bridge --tmpfs /tmp \
  --mount "type=bind,source=$repo/deploy/smoke.sh,target=/smoke.sh,readonly" \
  --entrypoint sh "$image" /smoke.sh > "$test_dir/strict.log" 2>&1; then
  echo 'FAIL: exclusive default unexpectedly shared UDP 5353' >&2
  exit 1
fi
grep -F 'No suitable network protocol available' "$test_dir/strict.log"
grep -F 'BRIDGE_MDNS_ALLOW_OTHER_STACKS=true' "$test_dir/strict.log"
docker run --rm --name "$probe" --network "container:$peer" --cap-drop ALL --group-add avahi \
  --security-opt no-new-privileges:true --tmpfs /run/bridge --tmpfs /tmp \
  -e BRIDGE_MDNS_ALLOW_OTHER_STACKS=true \
  -e MDNS_TEST_OBSERVER_BUS=unix:path=/observer/dbus.sock \
  --mount "type=bind,source=$test_dir/peer-run,target=/observer,readonly" \
  --mount "type=bind,source=$repo/deploy/smoke.sh,target=/smoke.sh,readonly" \
  --entrypoint sh "$image" /smoke.sh
docker run --rm --name "$probe" --network "container:$peer" --cap-drop ALL --group-add avahi \
  --security-opt no-new-privileges:true --tmpfs /run/bridge --tmpfs /tmp \
  -e BRIDGE_MDNS_ALLOW_OTHER_STACKS=true "$web_image"
test "$(docker inspect --format '{{.State.Running}}' "$peer")" = true
echo 'PASS: strict mode reproduces the conflict; opt-in supports receiver startup and web lifecycle with an existing Avahi responder still running. Physical source discovery and audio remain unverified.'
