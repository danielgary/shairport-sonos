# Windows and VS Code

## Web setup on the LAN

Prerequisites: Windows 11 22H2 or later, current WSL 2 with mirrored networking,
Docker Desktop running Linux containers, Node.js 22 or later on PATH, and VS Code.
Keep the checkout on a local Windows drive. UNC paths are rejected.

Choose **Windows: Sonos web UI (LAN)** in VS Code Run and Debug and press **F5**.
The first launch builds the pinned image and prepares the dedicated mirrored-WSL
runtime. Open <http://127.0.0.1:18080>. Select the interface/address matching your
Windows LAN, discover rooms, select the destinations to expose and apply. The UI opens without
a login. Selecting rooms advertises receivers; it does not start playback.
Choose the desired destination from your source's AirPlay picker.

The VS Code launcher supplements Linux discovery with read-only native Windows
SSDP results, refreshed once per minute on local IPv4 interfaces also present in
mirrored WSL. The manager verifies device descriptions and topology and lists
visible rooms, excluding bonded satellites. A discovered room
still needs a working AirPlay and speaker-to-HTTP network path. On this host,
native Windows SSDP found seven devices while Docker/WSL multicast found none;
the difference does not identify a firewall cause or prove audio playback.

Web room selection and receiver identities persist in `.windows/web-state`,
separately from the Docker preview's volume and single-room `config.windows.yaml`.
On first use, if no Windows web configuration exists, the launcher imports saved
Docker preview state while preserving receiver identities. It stops that specific
preview Compose project to free port 18080. If imported settings contain a
container-only address, select the actual LAN interface/address in the UI and apply.
Keep `.windows/web-state` across runtime upgrades. Stop debugging to stop all web
receivers cleanly. Run only one Windows launch for this workspace at a time.

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Web
# From another terminal:
Invoke-RestMethod http://127.0.0.1:18080/api/status | ConvertTo-Json -Depth 6
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action RefreshWebDiscovery
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Stop
```

Direct `-Action Web` refreshes discovery hints at startup; use
`RefreshWebDiscovery` for later refreshes. VS Code refreshes them automatically.
`-Action Status` and `-Action Doctor` still refer to the single-room YAML mode;
use the web UI or `/api/status` for web endpoints.

**Docker: Sonos web UI (Desktop preview)** only previews the container UI on this host.
It can serve the web page while Sonos multicast is unavailable. The native Linux
Docker Compose deployment is unchanged; see [web deployment and ports](WEB-UI.md).

## Single-room launch

Use the same prerequisites above for the existing YAML-configured receiver:

1. Open this folder in Windows VS Code. A Remote WSL window is unnecessary.
2. In Run and Debug, select **Windows: AirPlay to Sonos**, then press **F5**.
3. In the integrated terminal, select the interface for your Wi-Fi/LAN and the
   Sonos room. The first Docker build takes several minutes. Discovery and room
   selection do not start playback.
4. Select **Sonos AirPlay Bridge** on the source and play at low volume.
5. Stop debugging to stop this bridge and its supervised children. The stop task
   also handles forced debugger termination without stopping unrelated WSL apps.

No Go extension, host Go installation, or npm installation is needed. The built-in
JavaScript debugger runs `scripts/windows-launch.mjs`, which invokes the PowerShell
launcher. This is an application launch configuration, not Go breakpoint debugging.

The first launch creates ignored `config.windows.yaml`. Edit it while stopped to
change `receiver.name`, the selected interface/address, or target UUID. Keep
`receiver.mode: classic`; this build rejects AirPlay 2. The target's bootstrap IP
is a hint; the controller verifies the immutable UUID before playback. If the room
is grouped with other rooms, playback is refused unless
`target.allow_existing_group: true` explicitly enables that existing group.

The current private Windows configuration selects `audio.flac_encoding: verbatim`
for the next listening check. The repository default remains `compressed`; both
send lossless stereo FLAC. Verbatim uses reference FLAC 1.5.0 from the pinned image
and delivers more bytes for highly compressible audio. Controlled speaker trials
reached PLAYING promptly with verbatim while compressed silence stalled. Audible
onset and lyrics alignment still need the iPhone check below. WAV was evaluated,
failed on this speaker, and is not a supported production setting.

The optional `receiver.latency_offset_seconds` defaults to `0.0` and accepts
`-1.5` through `0.0`. The current private Windows configuration still uses `-1.0` as an
experiment for iPhone/Apple Music resume. It advances Shairport's classic PCM
release using the supported [upstream latency-offset setting](https://github.com/mikebrady/shairport-sync/blob/7ce90d89529dd760488f20592a7cbff626672f6c/scripts/shairport-sync.conf#L89-L94).
It leaves the 0.5-second startup target and queue capacities unchanged. Earlier
release reduces packet-retransmission tolerance; no one-second audible improvement
is guaranteed. To revert after dropouts, stop debugging, edit this field under the
existing `receiver` section of `config.windows.yaml`, then press F5:

```yaml
receiver:
  # Keep your existing name and mode fields.
  latency_offset_seconds: 0.0
```

The actual iPhone timing log shows 1000 ms effective latency with offset -1000 ms
and backend lead 200 ms, identifying a 2-second source schedule. The newly allowed
-1.5 value would leave 500 ms effective timing and about 300 ms before early PCM
release for this source, with less retransmission margin. -2.0 would leave zero
timing budget and is rejected. No private offset change has been made: first
complete the verbatim listening comparison at -1.0. This does not promise another
half-second acoustic improvement or establish suitability for other sources.

`audio.flac_header_padding_bytes` is a separate compatibility setting, accepting
`0` through `65536` and defaulting to `8192`. The current private Windows profile
uses `65536`: controlled tests on the configured speaker and subsequent iPhone
logs showed much faster media queries/Play acknowledgement. It adds valid FLAC
metadata without adding audio samples. The owner subsequently reported no apparent
audible-startup improvement and lyrics 2-3 seconds ahead; this is a control-timeout
workaround, not a successful audible-latency fix.
To compare, stop debugging, change only this field under your existing `audio`
section, press F5 and repeat the same source action:

```yaml
audio:
  # Keep your existing startup/buffer fields. Use 8192 to compare the default.
  flac_header_padding_bytes: 65536
```

## Single-room commands

Run from the repository root in PowerShell. `Run` builds, configures if needed, and
starts the receiver. `Prepare` builds/imports without choosing a room or starting
the receiver. `Configure` requires a prepared runtime and preserves an existing
configuration.

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Prepare
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Discover
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Configure
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Run
```

Use `Status` and `Stop` from another terminal while the receiver is running.
Run `Doctor` while stopped so its port checks can bind the receiver's ports:

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Status
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Doctor
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Stop
```

`Doctor` checks the Linux runtime and configured target. `Discover` combines
read-only SSDP results from Windows and WSL, deduplicating by UUID. If only Windows
receives multicast replies, the selected device's address becomes the bootstrap
hint for the Linux controller. Availability still requires Linux-to-speaker TCP
and speaker-to-Linux HTTP access.

For explicit setup without prompts, replace every example value with discovery
results and your mirrored Linux interface. This example deliberately contains no
real device identity:

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Configure -Interface eth1 -LanAddress 192.168.1.10 -TargetUUID RINCON_REPLACE_WITH_DISCOVERED_UUID -BootstrapIP 192.168.1.20
```

Select the **bridge: off-device tests** VS Code task, or run:

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Test
```

The test target runs Go race tests, the actual C adapter harness, real FFmpeg
checks, and simulated Sonos streaming. It does not send audio to a real speaker.

After `Prepare`, test the Windows launcher itself with an unreachable synthetic
target (stop any current receiver first):

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows-smoke.ps1
```

This checks Windows localhost readiness, duplicate launch protection, forced
debugger termination, post-debug cleanup and child reaping. The smoke configuration
and logs stay in `.cache/windows`; the real configuration is preserved.

## Runtime and persistence

The launcher builds the repository's pinned Docker image, exports its root
filesystem, and imports it into a dedicated `ShairportSyncSonos-<fingerprint>` WSL 2
distribution. Microsoft documents this [Docker export and WSL import procedure](https://learn.microsoft.com/en-us/windows/wsl/use-custom-distro).
Shairport, Avahi, D-Bus, FFmpeg, and the bridge run there as Linux processes with
the existing Go supervisor. The native Windows helper is used for discovery only
and is built with the pinned Go toolchain inside Docker.

The distribution runs as root inside WSL. This Windows runtime has a different
privilege boundary from the Compose service, which drops container capabilities.
The launcher does not install packages in your Ubuntu distribution, change the
default distribution, change network/firewall settings, or run global WSL shutdown.

Imported disks live under `%LOCALAPPDATA%\ShairportSyncSonos`. Dependency changes
create a new fingerprint; ordinary code changes refresh the managed binaries after
checking that this workspace is stopped. Old distributions are not automatically
deleted. `.cache/windows/runtime.json` records the current distribution. The
single-room receiver identity persists in `.windows/state` across runtime revisions.
Keep that directory and `config.windows.yaml`. Web mode instead persists selection
and endpoint identities in `.windows/web-state`. Temporary sockets/audio stay inside Linux.
Do not run the Compose receiver and the Windows receiver simultaneously.

The Linux supervisor is detached from the terminal. The VS Code process watches
its log; the post-debug task sends a verified TERM to the supervisor so normal
ownership checks and child shutdown can finish even after Windows kills the
debugger's process tree. Per-launch tokens prevent another launch's cleanup from
stopping an active owner. Logs and exit status are temporary files under
`/run/bridge-launch/session-<token>`; they are not receiver identity state.

## Networking

This launch deliberately uses WSL mirrored interfaces for multicast and direct
LAN binding. Docker Desktop host networking operates at layer 4 and does not give
containers direct access to host interfaces, so enabling it alone does not satisfy
this receiver's interface requirements. See [Docker host networking limitations](https://docs.docker.com/engine/network/drivers/host/).

If mirrored mode is not enabled, merge this setting into
`%USERPROFILE%\.wslconfig`, preserving your other settings:

```ini
[wsl2]
networkingMode=mirrored
```

Close your WSL work before applying that change with `wsl --shutdown`, then restart
Docker Desktop. This command interrupts all WSL distributions; the launcher never
runs it for you. Microsoft's [WSL networking guide](https://learn.microsoft.com/en-us/windows/wsl/networking)
describes mirrored-mode multicast, LAN access, and firewall requirements. Existing
WSL versions may also accept the older `[experimental]` location. The launcher
checks the effective mode and requires an interface/address also present in Windows.

Select the interface sharing the speaker/source network, not a VPN or a disconnected
Ethernet adapter. Guest Wi-Fi isolation and multicast filtering can prevent
discovery even when Internet access works. Do not use localhost or a NAT-only WSL
address as `network.lan_address`.

Ports used with the single-room default configuration:

| Traffic | Port | Purpose |
| --- | --- | --- |
| Inbound/outbound UDP multicast | 5353 | Avahi mDNS receiver advertisement |
| Inbound TCP | 5000 | Classic AirPlay control |
| Inbound UDP | 6001-6010 | Shairport audio/control/timing allocation |
| Inbound TCP | 8090 | Sonos fetches the FLAC stream |
| Loopback TCP only | 8091 | Management/status; do not open to the LAN |
| Outbound UDP multicast | 1900 | SSDP discovery; replies return to the request socket's ephemeral port |
| Outbound TCP | Device description/control URLs | Sonos local control, commonly port 1400 |

The classic build does not use NQPTP UDP 319/320. No event callback listener is used.
Web mode allocates separate ports for each saved room: TCP 5000-5015 for AirPlay,
UDP 6001-6160 for audio/control/timing and TCP 8090-8105 for speaker HTTP fetches.
Only enabled slots listen. Per-endpoint management TCP 10090-10105 stays on loopback.
The single-room firewall examples below cover only the first endpoint. Use the
web-mode commands below to scope access to the saved enabled slots.

## Firewall diagnosis

If the receiver appears in the AirPlay picker but selection never starts audio,
check the inbound path first. Windows can allow mDNS advertisements while WSL's
Hyper-V firewall blocks AirPlay TCP 5000, its UDP transport, or Sonos HTTP fetches.
Single-room F5 prints a read-only policy check before starting. Process readiness is not
evidence that another LAN device can connect.

Use the configured LAN address below (the example is synthetic). `Plan` and
`Check` do not modify the firewall. `Install` and `Remove` require an Administrator
PowerShell and touch only three named bridge rules. The script derives the local
IPv4 subnet from that assigned address and scopes access to that subnet:

```powershell
.\scripts\windows-firewall.ps1 -Action Plan -LanAddress 192.168.1.10
.\scripts\windows-firewall.ps1 -Action Check -LanAddress 192.168.1.10
.\scripts\windows-firewall.ps1 -Action Install -LanAddress 192.168.1.10
```

For web mode, derive the slots from the persisted configuration rather than assuming
room numbers are contiguous. Run `Plan` and `Check` first, then run `Install` from
an Administrator PowerShell if the required exceptions are missing:

```powershell
$web = Get-Content .windows/web-state/web-config.json -Raw | ConvertFrom-Json
$slots = @($web.endpoints | Where-Object enabled | ForEach-Object { [int]$_.slot })
.\scripts\windows-firewall.ps1 -Action Plan -LanAddress $web.lan_address -EndpointSlots $slots
.\scripts\windows-firewall.ps1 -Action Check -LanAddress $web.lan_address -EndpointSlots $slots
.\scripts\windows-firewall.ps1 -Action Install -LanAddress $web.lan_address -EndpointSlots $slots
```

Select at least one room first. `-EndpointSlots` opens only those slots' AirPlay
TCP, audio UDP and Sonos HTTP ports, plus shared mDNS. It replaces the three
named bridge rules, so rerun it after changing the enabled slots. It does not
open the loopback web UI or per-endpoint management ports.

For single-room mode, pass `-AudioPort` if it differs from 8090. Global firewall
defaults and unrelated rules are unchanged. If the address/subnet changes,
rerun Install with the new address. Roll back with the same command and
`-Action Remove`. The launcher never installs firewall rules automatically.

The bridge publishes only IPv4 addresses because its AirPlay listener binds IPv4.
Avahi's `use-ipv6=no` alone still permits AAAA records over IPv4 mDNS; the generated
configuration also sets `publish-aaaa-on-ipv4=no`. The NSS warning and absence of
static Avahi service files are not connection failures: Shairport registers its
service dynamically through D-Bus.

The patched receiver prints fixed `RTSP connection accepted` and `closed` messages.
One pair around startup comes from the local readiness probe. A new pair when
selecting the receiver proves a TCP conversation reached Shairport, but does not
prove negotiation or decoded audio. Look for `session transition` logs and growing
`pcm_frames` in Status next. Do not enable upstream `-v`/`-vv` as a workaround;
the pinned source can log authentication material at those verbosity levels.

On the tested host, native Windows SSDP discovered seven Sonos devices while WSL
SSDP returned none; WSL TCP access to device descriptions worked. This establishes
a difference between network paths, not a confirmed firewall cause. First rerun
`Discover`, then `Doctor`; a successful SOAP request does not prove that a source
can see the receiver or a speaker can fetch its stream.

Inspect Hyper-V firewall policy in PowerShell:

```powershell
$wslCreator = '{40E0AC32-46A5-438A-A0B2-2B479E8F2E90}'
Get-NetFirewallHyperVVMSetting -PolicyStore ActiveStore -Name $wslCreator
Get-NetFirewallHyperVRule -VMCreatorId $wslCreator
```

If your firewall policy blocks required inbound traffic, an administrator can add
these scoped rules. Replace the example addresses with the configured host IPv4
and your actual LAN subnet. These are explicit host changes, are not run by the
launcher, and apply to WSL traffic at those addresses/ports, not just this distro.
Managed firewall policy may override local rules.

```powershell
$wslCreator = '{40E0AC32-46A5-438A-A0B2-2B479E8F2E90}'
$bridgeAddress = '192.168.1.10'
$sourceSubnet = '192.168.1.0/24'
New-NetFirewallHyperVRule -Name SonosBridgeTCP -DisplayName 'Sonos bridge AirPlay and HTTP' -Direction Inbound -Action Allow -VMCreatorId $wslCreator -Protocol TCP -LocalAddresses $bridgeAddress -LocalPorts 5000,8090 -RemoteAddresses $sourceSubnet
New-NetFirewallHyperVRule -Name SonosBridgeAudioUDP -DisplayName 'Sonos bridge AirPlay UDP' -Direction Inbound -Action Allow -VMCreatorId $wslCreator -Protocol UDP -LocalAddresses $bridgeAddress -LocalPorts '6001-6010' -RemoteAddresses $sourceSubnet
New-NetFirewallHyperVRule -Name SonosBridgeMDNS -DisplayName 'Sonos bridge mDNS' -Direction Inbound -Action Allow -VMCreatorId $wslCreator -Protocol UDP -LocalAddresses $bridgeAddress,'224.0.0.251' -LocalPorts 5353 -RemoteAddresses $sourceSubnet
```

Remove only these rules if rolling back:

```powershell
Remove-NetFirewallHyperVRule -Name SonosBridgeTCP,SonosBridgeAudioUDP,SonosBridgeMDNS
```

The rule parameters and WSL creator identity follow Microsoft's
[Hyper-V firewall guide](https://learn.microsoft.com/en-us/windows/security/operating-system-security/network-security/windows-firewall/hyper-v-firewall)
and [New-NetFirewallHyperVRule reference](https://learn.microsoft.com/en-us/powershell/module/netsecurity/new-netfirewallhypervrule).
Windows Defender or third-party endpoint policy can impose additional filtering.
Do not disable the firewall or broadly allow all WSL inbound traffic as a workaround.

## Evidence and remaining hardware checks

On 2026-11-23, the Windows path was exercised with WSL 2.5.10, Docker Engine
29.9.3 through Docker Desktop, and Node.js 24.18.0. Dedicated runtime import,
mirrored-interface validation, receiver readiness/status, graceful stop,
interactive room selection and read-only discovery/target topology were tested.
After scoped firewall and IPv4 advertisement fixes, the owner's source connected:
logs show accepted RTSP, 1,039,077 decoded PCM frames and successful Sonos Play.
The owner initially reported excessive play/pause delay. After the first latency
revision, the owner estimated pause-to-silence at about 1.5 seconds. Source is now
confirmed as iPhone with Apple Music; model/iOS version and a synchronized
measurement remain pending. Two adapter IPC disconnect warnings
were observed in the earlier run. Neither
30-minute playback nor four-hour endurance is qualified.

The latency revision lowers the startup target from 2 to 0.5 seconds while keeping
4 seconds of PCM capacity, removes a duplicate Stop-state query, and adds timing
logs around startup and flush/Stop. Upstream no-delay-output priming silence was
identified as another avoidable buffer contribution and is now bypassed only for
the bridge backend. Actual-upstream tests confirm removal of artificial lead-in
frames while preserving source silence and loss-concealment audio. The receiver
also logs RTSP FLUSH and numeric IPC error categories to help identify late source
events or disconnects. These changes do not promise a measured end-to-end delay.
The revised Docker test build, full Go race suite, actual C harness, simulator
sessions, runtime/native Windows helper builds and isolated runtime smoke pass.
Subsequent owner observations are recorded below; full hardware acceptance remains pending.

A later trace showed a 10.93-second reset, cleanup timeout and queue overflow.
Those software intervals cannot be equated to the owner's audible estimate.
The reset correction lets new PCM encode while the old owned Stop is pending;
new Play waits for confirmed Stop. It closes old HTTP after ownership validation
and the controlled-Stop marker, before Stop SOAP, to release a potentially blocked
decoder read. Rapid flush and cancellation preserve cleanup of the original owner.
Bridge/Sonos regression tests reproduce the software failures and pass with these
corrections. The full revised Docker test build, C harness, Go race suite,
simulator sessions, runtime/Windows helper builds, isolated runtime smoke, Go vet
and Compose validation pass. The entire physical cause of the audible delay
remains unverified.
Three read-only WSL observations of the stopped target took 164 ms (including
description), then 34 ms and 28 ms; individual SOAP calls took 8-43 ms. This sample
does not establish active-stream Stop latency or physical-speaker delay.

After the reset correction, the owner reports that iPhone Apple Music pauses
"almost immediately"; resume still takes about 2-3 seconds. This is a qualitative
observation, not a stopwatch result. Resume latency remains under investigation.
New Status timestamps and interval logs separate first PCM arrival, startup-ready
and Play acknowledgement; targeted race tests pass. Generation age can include
time spent paused and must not be interpreted as startup delay.
The -1.0-second private latency-offset experiment passes all Go race tests, the
actual C harness, Go vet, Compose validation, runtime/Windows helper builds and
isolated receiver smoke with the generated -1.0 setting. Final simulator streaming
also passes, including injected Play recovery and owned Stop. Actual iPhone/Sonos
resume timing and endurance remain pending; resume is not claimed fixed.

New evidence with -1.0 offset: first PCM arrived about 0.94 seconds after generation
creation and prebuffered in about 0.52 seconds, but GetMediaInfo took 1.337/1.778 seconds and
later timed out. Controlled silent probes on the already stopped configured
speaker changed transport without volume changes: 8192-byte padding timed out,
while 65536-byte padding yielded 12/16 ms media queries and 79/138 ms Start.
Owned Stop succeeded for the padded probes; one still reported TRANSITIONING
after two seconds, so this is not audible acceptance. A metadata-only change
failed and was reverted.

After the owner's F5 restart with padding 65536, real iPhone logs show 176/139 ms
from startup-ready to Play acknowledgement, first PCM at generation age 0.76/0.98 seconds,
prebuffer 505/520 ms and no media timeout. The setting addresses the demonstrated
control-stage stall; neither the internal Sonos read threshold nor acoustic gain
is established. Final Docker race tests (including padding 0/8192/65536), C harness,
simulator recovery/owned Stop, runtime/Windows helper builds, supervisor smoke,
Go vet and Compose validation pass.

Latest owner feedback: the padding change made no apparent difference to
button-to-audible startup, and Apple Music lyrics remain consistently 2-3 seconds
ahead of Sonos audio during playback. Audible latency and lyrics alignment have
therefore failed acceptance, despite the faster Play acknowledgement. The bridge
does not have a precise downstream playback clock. An active read-only sample
did report PLAYING with RelTime 4/5/6 seconds over 2.07 seconds, AbsTime
NOT_IMPLEMENTED and TrackDuration 0. Status immediately afterward showed 7.94
seconds of submitted PCM with zero local PCM queue and HTTP unread bytes. This
supports downstream backlog; it does not establish exact acoustic delay or explain
the entire lyrics lag. Keep settings fixed during read-only format/capability and
source/position/acoustic comparisons. Coarse progress is available, but must not
be treated as precise DAC timing.

The new verbatim profile retains padding 65536, startup target 0.5 seconds and
receiver offset -1.0. Two controlled silent trials reached PLAYING in 873/855 ms
after first PCM; reducing prebuffer to 0.1 seconds gave 872 ms and was not retained.
RelTime progressed and owned Stop succeeded. These are renderer-state results,
not acoustic acceptance. Full Docker race/C harness tests, both encoding-mode
end-to-end simulations, production build, supervisor smoke, Go vet and Compose
pass. Windows preparation imported the new runtime and verified reference FLAC
1.5.0 plus the private configuration.

The owner has now restarted F5 and iPhone Apple Music is playing with verbatim.
The new run records first PCM 856 ms after FLUSH, 504 ms prebuffer and 89 ms
Play acknowledgement, with zero queue depth and no overruns/retries. Coarse
PLAYING positions 16/17/18 seconds correspond to 17.161/18.111/19.077 seconds of
submitted PCM with zero local queue and HTTP unread bytes. This is progress
evidence; the listening/lyrics reply is still pending. A subsequent resume FAILED
with 14 or more recoveries after reset/broken-pipe errors within 70 ms of starting.
Source Stop cleaned up in 206 ms. The owner now reports that latency seems better,
but pause/resume skips ahead a few seconds. Lyrics alignment was not explicitly
confirmed. HTTP probe-close handling now grants non-timeout Write/Flush failures
the reconnect grace period; broken-pipe/reset byte-continuity tests pass. Full
Docker race/C harness tests and both encoding-mode end-to-end runs pass; Windows
Stop/Prepare installed the corrected binary. Keep the private offset at -1.0 and
startup at 0.5, press F5, then repeat pause/resume.
The corrected implementation has not yet passed the audible skipping check.
This is not a source-qualification pass. For the next run, confirm `flac_encoding: verbatim`
in Status. Listen for at least
20 seconds, then repeat pause/resume at low volume
and record audible start/stop delays, timestamped RTSP/adapter FLUSH logs and
`Status` in
[HARDWARE-TESTS.md](HARDWARE-TESTS.md). Then play music for 30 minutes and record
model/firmware/source/mode/host in
[HARDWARE-TESTS.md](HARDWARE-TESTS.md). Run the full four-hour and disruption matrix
there. Inspect `Status` during playback for occupancy and generation changes;
these measurements are not physical-speaker latency. Logs remain in the integrated
terminal. Keep logs containing device details and raw captures out of Git.

While playing, collect status in a second terminal:

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Status
```

Compare FLUSH `unix_ms` values, adapter `callback_elapsed_ms`/`lock_wait_ms`, and
the bridge's Stop timing. These show software stages; measure the audible stop
separately rather than interpreting a SOAP response as silence.
For resume, also capture `generation_first_pcm_at`, `generation_startup_ready_at`
and `generation_play_acknowledged_at`, plus log intervals `since_first_pcm_ms`
and `since_startup_ready_ms`. Measure the source action to first audible sound
independently. The new diagnostics do not claim a resume-latency fix.
RTSP RECORD also has `unix_ms` when received. A resume can reuse the current
session without another RECORD, so its absence is not itself a failure. Record
`receiver.latency_offset_seconds` with each timing comparison.
Also record `audio.flac_header_padding_bytes`. The dedicated off-device padding
test and exact profile comparison procedure are in [HARDWARE-TESTS.md](HARDWARE-TESTS.md).
