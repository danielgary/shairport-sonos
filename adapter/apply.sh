#!/bin/sh
set -eu
# Must be invoked in the upstream checkout. Refuse silently drifting interfaces.
test "$(git rev-parse HEAD)" = 7ce90d89529dd760488f20592a7cbff626672f6c
git apply --check /adapter/shairport-sync.patch
git apply /adapter/shairport-sync.patch
cp /adapter/audio_bridge.c ./audio_bridge.c
# Exercise the actual patched priming branch in the existing C backend harness,
# without duplicating its policy or requiring a real sender or speaker.
awk '/BRIDGE_PRIMING_TEST_BEGIN/ { copying=1; next }
     /BRIDGE_PRIMING_TEST_END/ { copying=0; found++; next }
     copying { print }
     END { if (found != 1) exit 1 }' player.c > bridge_priming_test.inc
