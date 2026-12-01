# Status

Updated 2026-12-01. Shared-host Docker diagnosis found an empty configuration
volume, followed by an Avahi UDP 5353 conflict when rooms were saved. Existing
listeners included Homebridge and two Avahi processes. The empty volume's cause
is unknown. Added explicit `BRIDGE_MDNS_ALLOW_OTHER_STACKS=true` opt-in; default
remains exclusive. Coexistence also disables automatic Avahi address publication,
using the pinned Shairport's existing per-port forward records. Port sharing
alone failed with repeated reverse-record collisions in the first regression.
The completed correction passed isolated AMD64 multicast resolution from another
Avahi daemon, preserved its reverse hostname, and passed receiver/web lifecycle,
identity, crash recovery and shutdown checks. Go vet/race tests and Compose checks
passed. CI now includes the shared-host regression. The [v0.1.2 release workflow](https://github.com/danielgary/shairport-sonos/actions/runs/46773542349)
passed native AMD64/ARM64 verification and published both images and installation
assets. Public asset checksums, anonymous registry manifest access, both platform
entries and the Compose image digest were verified. Installation on the owner's
server is pending. Next task: install there, confirm source discovery and audio, verify saved rooms
across recreation, then repeat the idle/endurance test. Hardware recovery remains
unverified. See [troubleshooting](TROUBLESHOOTING.md#shared-host-mdns-conflicts).

On November 24, the owner reported that the single-room iPhone/Apple Music
setup "works perfectly" after the reconnect correction. This is qualitative
single-room evidence, not measured acoustic timing, 30-minute acceptance or a
four-hour endurance result. Earlier failed attempts remain in HARDWARE-TESTS.md.

Release automation added for the public project name `shairport-sonos` at
`danielgary/shairport-sonos`. Branches/PRs and release tags share native AMD64/ARM64
verification. Version tags publish tested architecture images to GHCR, combine
their manifest, and attach digest-pinned Compose/install/checksum files to a
GitHub release. The repository is public and MIT licensed. The first attempt,
v0.1.0, pushed its images but failed extracting the manifest digest; the corrected
v0.1.1 workflow completed publication with native tests and image smoke tests on
both architectures. The owner made GHCR public; anonymous pulls of both v0.1.1
architectures succeeded. Downloaded release files passed checksum and Compose
validation, and the Compose digest matched the live registry manifest. The pulled
AMD64 image also passed web startup/restart/shutdown smoke checks. README has
validated Linux LAN and Windows Docker Desktop UI-preview Compose examples.
Publication does not establish new audible hardware support.

A separate branch CI run exposed an intermittent initial RTSP probe reset.
The web integration harness now gives newly started receivers up to five seconds
to answer OPTIONS, retrying only transport errors. Bad protocol responses and
unaffected receivers still fail immediately. Focused reset/deadline/cancellation
tests and three consecutive real two-receiver lifecycle runs passed. This changes
test readiness checks, not the published v0.1.1 receiver implementation.
The subsequent [branch CI run](https://github.com/danielgary/shairport-sonos/actions/runs/46177122876)
passed on native AMD64 and ARM64, including the corrected lifecycle checks.
The [v0.1.1 release run](https://github.com/danielgary/shairport-sonos/actions/runs/46176298406)
also completed successfully through image and GitHub release publication.

- Milestone 0 implemented: pinned dependencies, Docker, CLI, strict YAML,
  persistent identity, receiver supervision, bounded encoding and local tests.
- Milestone 1 real source discovery/decode and single-room playback observed.
  iPhone model/iOS and Beam generation/firmware still need recording.
- Milestone 2 pending the documented 30-minute continuous audible run.
- Milestone 3 implemented and simulator-tested: generation ordering, ownership,
  group refusal, volume, cancellation, reset and reconnect grace.
- Milestone 4 pending four-hour music and the full disruption matrix.

The successful private profile uses classic AirPlay, verbatim FLAC, header
padding 65536, startup 0.5 seconds and receiver offset -1.0. Compressed FLAC
stalled on silent-stream probes; verbatim reached PLAYING in 855-873 ms, without
claiming exact speaker output timing. Probe disconnects now get bounded reconnect
grace instead of causing immediate whole-generation recovery. Timeout, retention
and expired-grace failures remain bounded. WAV was evaluated and rejected.

New requested scope: a local web manager for interface selection, Sonos discovery
and up to 16 independent room destinations, with shared private Avahi/D-Bus.
Packaging uses compose.web.yaml and persistent web state; the image defaults to
web setup. Existing compose.yaml and Windows F5 retain explicit single-room run.
Web/multi-endpoint implementation is complete. Saved selections retain UUIDs,
receiver identities and port slots; topology filtering excludes bonded satellites.
No multi-room hardware success is claimed. No registry publication has been made.

Validation passed: Docker C harness, all Go race tests, both FLAC-mode simulator
runs, production/supervisor smoke, Windows lifecycle checks, vet and both Compose
files. Web tests cover direct API access, origin guards, strict bounded configuration,
discovery cancellation, state persistence and endpoint isolation. Browser tests
cover selection/save, offline rooms and desktop/mobile layout.
Isolated amd64 and emulated ARM64 containers exercised two real Shairport receivers,
RTSP OPTIONS, independent disable, restart persistence, reenable and graceful
listener cleanup. Forced endpoint crashes recovered without restarting the other
endpoint; pinned Tini reaped orphaned receivers. ARM64 uses the same dependency
pins, with no native ARM hardware playback claim.
These are off-device checks, not audible multi-room playback evidence.

Standalone amd64 and ARM64 image archives, checksums and a build-free Compose file
are in ignored artifacts/. The image was not published to a registry.
The Docker Desktop entry is now explicitly a UI preview. Its private interface
cannot provide the required LAN discovery/reception on this host. Port 18080 is
published for that preview; port 8080 was already occupied by IIS.

November 28 discovery fix: native Windows SSDP found seven devices while Docker
and mirrored WSL found zero. Added `Windows: Sonos web UI (LAN)`, reusing the
Docker-built Linux runtime in mirrored WSL with native Windows discovery hints.
The real web API now returns six topology-verified rooms and exposes the real
LAN interface. Hints refresh at startup and every minute in the VS Code launcher.
First-use state import preserves existing Docker receiver identities; setup and
shutdown use the existing owned-launch lock. Tested the actual launch, read-only
room discovery, hint refresh and clean Stop. Validation processes were stopped;
press F5 on the Windows LAN web entry to run it. No host network/firewall changes.
Full Go race tests, both FLAC simulator runs and extended Windows lifecycle tests
passed. Audible playback on this new web launch remains unverified.

November 28 AirPlay visibility follow-up: all four enabled receivers were running
and their private Avahi registrations resolved to the selected LAN address and
distinct RTSP ports. The owner then confirmed that they appeared in the iPhone's
AirPlay picker after being asked to reopen it. No receiver restart, mDNS code or
host network changes were made during this check. The initial visibility delay
remains unexplained; a Windows probe against the shared mirrored address did not
see the registrations and is not a reliable substitute for source-device testing.
The owner subsequently reported unable-to-connect errors; no new accepted RTSP
connection appeared in the receiver logs. Installed bridge firewall exceptions
covered only the original slot while WSL's default inbound policy was Block.
The firewall helper now supports explicit enabled endpoint slots with scoped
TCP/UDP ports. Off-device PowerShell tests pass for exact noncontiguous slot
ports, default/custom single-room behavior, invalid input and read-only checks.
With owner approval, installed the four-slot rule update and verified all three
active rules match the scoped plan; default inbound remains Block. The first
update attempt made no changes because Set-NetFirewallHyperVRule cannot select
by both Name and DisplayName; corrected the update parameters, checked Windows
WhatIf behavior and successfully retried. All four receivers remain ready without
a restart. The next task is to retry from the iPhone and verify audible playback.

November 28: removed web access tokens, login UI, token CLI/environment setting
and VS Code retrieval task at the owner's request. UI and API load without
credentials, including non-loopback container listeners. Web race tests and
amd64/ARM64 startup smoke checks passed. Browser checks cover unauthenticated
discovery/configuration/save against synthetic rooms. Added a dark theme with
cyan/violet accents, subtle glows and ordinary system fonts; desktop and mobile
rendering and interactions passed. Docker images and standalone archives include
these changes. Existing receiver identities and room selections are preserved.
Next hardware task: qualify
AirPlay discovery and independent playback for selected rooms on the chosen Docker
host. See [WEB-UI.md](WEB-UI.md) and [HARDWARE-TESTS.md](HARDWARE-TESTS.md).
