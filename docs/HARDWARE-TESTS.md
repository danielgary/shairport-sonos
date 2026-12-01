# Hardware qualification record

## Linux Docker discovery failure, 2026-12-01

The owner reported that AirPlay destinations disappeared after leaving a Docker
deployment running for two days. This is not evidence of two days of continuous
audio. The manually restarted v0.1.1 container reported manager liveness, but
`/api/status` showed `configured:false` and no endpoints. Its named state volume
was mounted and empty. Whether configuration had previously been saved to this
deployment remains unknown; no state-loss mechanism has been established.

After configuring rooms, Avahi 0.8 failed with `No suitable network protocol
available`. Owner-provided `sudo ss -ulpn 'sport = :5353'` output showed IPv4
listeners from Homebridge, Node, Edge and two Avahi processes. The bridge's
exclusive bind conflicts with those listeners. CPU architecture was reported as
x86_64. Exact host OS/kernel, source and selected speaker versions are pending.
Raw output, process identifiers and personal device identifiers are not retained.

The coexistence correction is an explicit deployment option. Installation on the
owner's host, source-device visibility, playback, persistence across recreation
and endurance are pending. Do not mark the original disappearance resolved from
an off-device startup test.

Off-device evidence: `scripts/mdns-coexist-test.sh` reproduced the exact startup
error with an existing Avahi listener. Port sharing alone then caused repeated
reverse-record collisions. The final correction also disables automatic address
publication; the pinned Shairport provides forward records for its configured
address and port. A separate Avahi daemon resolved the AirPlay service over
multicast to the correct IPv4 and port while retaining its own reverse hostname.
Receiver readiness, identity persistence, two-endpoint lifecycle, crash recovery
and shutdown passed locally on AMD64 and in CI on native AMD64 and ARM64.
The v0.1.2 release workflow completed successfully; its public assets and manifest
digest were checked. This does not establish source-device or audible playback
success on the owner's host.

## Windows web discovery, 2026-11-28

Read-only comparison: native Windows SSDP found seven devices. Docker Desktop's
bridge network and the mirrored WSL interface each returned zero SSDP devices.
The existing speaker description endpoint remained reachable by HTTP.

The new `Windows: Sonos web UI (LAN)` launch uses the Docker-built Linux runtime
in mirrored WSL and native Windows SSDP bootstrap hints. The web API verified six
visible rooms through device descriptions and topology; the seventh device was
excluded by topology filtering. Models/firmware observed:

| Model | Software version |
| --- | --- |
| Sonos Amp | 98.0-82170 |
| Sonos Beam | 98.0-82170 |
| Sonos Connect | 86.11-82170 |
| Sonos Play:1 | 86.11-82170 |
| Sonos Play:3 | 86.11-82170 |
| Sonos Playbar | 86.11-82170 |

Verified Windows localhost UI access, actual mirrored LAN interface enumeration,
native hint refresh and read-only `/api/discover`. No playback was initiated;
AirPlay reception, simultaneous sessions and audible timing in this new web
launch remain unverified. At that point firewall rules covered the previously
tested single endpoint; the later update is recorded below.
Launch/status commands are in [WINDOWS.md](WINDOWS.md#web-setup-on-the-lan).

Follow-up the same day: the owner initially saw no AirPlay destinations. All four
enabled receivers were ready and their private Avahi registrations resolved to the
configured IPv4 address with distinct ports. After being asked to reopen the
iPhone AirPlay picker, the owner reported that they appeared. No code, receiver
restart or network change preceded that observation, so the delay's cause is
unproven. The owner then reported "unable to connect" when selecting a room.
Receiver logs showed no new accepted RTSP connection beyond startup probes.
Read-only firewall inspection found default inbound Block and bridge exceptions
for slot zero only; the other three slots lacked bridge TCP/UDP exceptions.
With explicit owner approval, updated the existing three bridge firewall rules
for slots 0 through 3: TCP 5000-5003 and 8090-8093, UDP 6001-6040 and existing
mDNS 5353. Access remains scoped to the configured LAN IPv4 address and local
subnet. The first attempt failed parameter binding without modifying rules;
corrected the Set command's Name/DisplayName selection and retried successfully.
ActiveStore readback matched all three planned rules with default inbound still
Block. Four receivers remained ready; no restart was performed. Source retry
and audible playback are pending.
This is successful source-device visibility followed by a connection failure,
not successful multi-room audio reception or playback.

## Earlier playback evidence

Latest owner report, 2026-11-24: the existing single-room iPhone/Apple Music
setup "works perfectly." This follows the earlier HTTP reconnect correction and
connection-failure investigation below. It establishes positive qualitative
playback feedback; the report does not provide elapsed listening duration,
measured acoustic latency, a counted pause/resume matrix or explicit lyrics
alignment results. Keep the previous failures in this record. Multi-room web
configuration and simultaneous destinations are a new requested scope and remain
unverified on hardware. The known private profile is classic AirPlay, verbatim
FLAC, 65536-byte header padding, 0.5-second startup and -1.0-second receiver offset.

Record date: 2026-11-23. Native Windows SSDP discovered seven actual Sonos devices
and read their descriptions. WSL connected to a speaker's TCP 1400 listener and
`doctor` resolved a Play:1's UUID and single-room topology using its bootstrap hint.
These discovery checks did not change transport. A subsequent owner-initiated
AirPlay session reached decoded audio and the Sonos Play stage, as recorded below.
Full acoustic acceptance remains **UNVERIFIED**. Personal identities remain in
ignored local files.

First source attempt, 2026-11-23: owner saw the receiver in the AirPlay picker,
selected it, and reported that streaming never began. Supplied logs showed only
receiver readiness, with no audio session evidence. Windows WSL policy inspection
found default inbound blocking and no explicit bridge port exceptions. Avahi also
published an IPv6 address despite the IPv4-only listener; this configuration was
corrected. With explicit owner approval, installed three host/subnet-scoped WSL
firewall rules and verified their active settings, leaving global inbound Block.
The actual Windows launch/forced-stop test passed after these changes. Do not
exclude this failed attempt from the qualification record.

Source retry, 2026-11-23: logs show accepted RTSP, 1,039,077 decoded PCM frames,
and a successful Sonos Play response with a `starting` to `playing` transition.
The owner reported that play/pause took too long; source details were not yet
provided at that point. First prepare-to-starting took 3.73 seconds, then
starting-to-playing took 1.92 seconds. Those are software stage timings, not
measurements of sound at the speaker. Two adapter IPC disconnect warnings were
also recorded. No 30-minute or four-hour acceptance follows from this evidence.

First latency revision: startup target changes from 2 seconds
to 0.5 seconds while decoded capacity stays at 4 seconds. The Stop poll removes
a duplicate SOAP observation and logs distinguish flush reception, Stop completion,
and startup readiness. An upstream priming-silence burst for outputs without delay
reporting was identified and bypassed only for the bridge backend. Against the
actual pinned receiver, a two-second synthetic lead-in produces zero artificial
frames for the bridge and the original 88,200 frames for other backends. Tests
also preserve source silence and loss-concealment PCM. Patch applicability, receiver
compile and C harness pass; subsequent owner observations are below. Keep
results from before and after this revision separate.

Post-revision owner retry, 2026-11-23: owner estimates about 1.5 seconds from
pause to silence. Latest runtime logs show startup target 0.5 seconds, a cleanup
timeout after 5.005 seconds, and a separate controlled reset taking 10.930 seconds
with IPC queue_full and decoded PCM overflow. There is no synchronized button-press
timestamp, so these durations cannot be equated to the audible pause estimate.
This run failed reset qualification; it is not acceptance evidence.
Three off-device race-test runs with paced 352-frame/8 ms input delivered actual
FLAC audio over HTTP in 102-104 ms and decoded back to sample-exact PCM. This
excludes source and Sonos buffering and did not justify changing encoder flags.
The revised Docker test build passes the actual C harness, all Go race tests,
and two simulator sessions with injected Play failure recovery and owned Stop.
Runtime/native Windows helper builds and isolated runtime smoke pass, including
readiness, child reaping, identity persistence and required-child failure handling.
These are off-device checks; they do not establish acoustic latency.

Reset correction, 2026-11-23: the replacement generation now accepts/encodes PCM
while the old owned Stop is pending, but its Play waits for confirmed Stop. Rapid
flushes replace only the waiting generation; source Stop cancels/joins the reset
and cleans the original owner. HTTP retirement now follows the ownership check
and controlled-Stop marker, before sending Stop SOAP. This avoids leaving a
decoder's HTTP read open while waiting for its Stop response. Regression tests
reproduce that dependency and a lost Stop reply, verify no duplicate Stop on retry,
and check cancellation-aware serialization and lock-free acquisition tracking.
Bridge race tests pass with 320 small PCM records during pending Stop, rapid flush
and cancellation. Canceled Start completions cannot publish stale playing state.
The full revised Docker test build passes the C harness, all Go race tests and
two simulated sessions with failed-Play recovery and owned Stop. Runtime/Windows
helper builds, isolated lifecycle smoke, Go vet and Compose validation pass.
These are verified software defects and off-device corrections, not proof of the
cause of the entire audible estimate. The subsequent physical retry is below.

Timestamped RTSP FLUSH and adapter-submission logs now separate handler arrival,
callback duration and mutex wait. The hardware recheck must correlate these with
the user's source action and audible silence; no existing trace establishes that
full timing chain.

Read-only control probe, same WSL runtime, 2026-11-23: three observations of
topology/media/transport took 164 ms, 34 ms and 28 ms. The first included a 58 ms
device-description fetch; individual SOAP requests took 8-43 ms. The device was
STOPPED and the probe sent no transport mutations. This small idle sample did not
show a consistent 1.5-second control delay. It did not exercise Stop during an
active HTTP stream or measure acoustic output.

Latest owner retry, 2026-11-23: source confirmed as iPhone with Apple Music. After
the reset correction, pause is reported as "almost immediately" while resume
still takes about 2-3 seconds. These are qualitative owner observations without
a synchronized stopwatch/recording trace. iPhone model and iOS version remain
unknown. This records improved perceived pause behavior, not a measured pause
bound, successful resume correction, or 30-minute/four-hour acceptance.

Resume investigation now logs generation first PCM, startup-ready and Play-ack
timestamps, plus intervals between those stages; targeted race tests pass. A
generation can exist while paused, so generation age alone is not startup delay.
No successful resume correction is claimed.

Resume scheduling experiment, 2026-11-23: `receiver.latency_offset_seconds` now
initially accepted -1.0 through 0.0. The repository default remains 0.0; the private Windows
configuration selects -1.0 for the owner's iPhone/Apple Music trial. This advances
classic PCM release using Shairport's existing latency-offset setting. The startup
target stays 0.5 seconds and queue capacities are unchanged. The tradeoff is less
time for packet retransmissions; an audible one-second reduction is not promised.
Record delay, dropouts and recovery compared with 0.0. Restore 0.0 and restart F5
if dropouts appear. All Go race tests, actual C harness, Go vet and Compose
validation pass. Runtime/Windows helper builds and isolated receiver smoke with
-1.0 pass, including generated upstream configuration, readiness, child reaping,
identity and required-child failure. The final two-session simulation passed
178,224 FLAC bytes, injected Play recovery and owned Stop; the test image exported.
Actual iPhone/Sonos resume timing and endurance remain pending. RTSP RECORD logs include
`unix_ms`; the source need not issue another RECORD on each resume.

FLAC header investigation, 2026-11-23: real iPhone logs with the -1.0 offset show
first PCM around 0.94 seconds after generation creation, local prebuffer around
0.52 seconds, then GetMediaInfo calls taking 1.337/1.778 seconds and a later
three-second timeout.
This locates an observed control-stage bottleneck, separate from acoustic delay.

Controlled silent probes used the already stopped configured speaker and changed
its transport, with no volume change. These were real-device tests, separate from
the isolated simulator. With default 8192-byte FLAC padding, about 8524 encoded
bytes were available at 0.55 seconds; GetMediaInfo timed out after three seconds,
as did the cleanup query, after which local HTTP was closed. A metadata-only
change also failed and was reverted. Changing only FLAC PADDING to 65536 bytes
produced GetMediaInfo in 12/16 ms and full Start in 79/138 ms; owned Stop succeeded.
The second padded probe still reported TRANSITIONING after two seconds. No audible
success or precise internal Sonos read threshold can be inferred from these probes.

The owner restarted F5 with the new padding profile. Real iPhone logs then showed
startup-ready to Play-ack intervals of 176/139 ms, first PCM at generation age
0.76/0.98 seconds and local prebuffer 505/520 ms, without a media-query timeout.
These are software
stage improvements. Source-action-to-sound still requires independent measurement.

`audio.flac_header_padding_bytes` is validated from 0 through 65536. The repository
default remains 8192; private Windows configuration uses 65536. It adds valid FLAC
metadata, no PCM samples or invented duration. Dedicated pinned-FFmpeg tests pass
sample-exact silent decode, unknown total sample length, bounded retention and a
64 KiB live HTTP read before input EOF. The final Docker test image passes all Go
race tests (padding 0/8192/65536), the actual receiver C harness and two simulator
sessions with 178,224 bytes, failed-Play recovery and owned Stop. Runtime/Windows
helper builds, isolated supervisor smoke, Go vet and Compose validation pass.
The current iPhone runtime already uses the new profile; no further restart is
required to measure it. Only selected-padding readiness logging was added afterward.

Latest owner result, 2026-11-23: padding made no apparent difference to the interval
from pressing play to audible sound. During continuing playback, Apple Music
lyrics remain consistently about 2-3 seconds ahead of Sonos audio. This is failed
audible-latency and lyrics-alignment acceptance, despite the improved 139/176 ms
Play-ack intervals. The estimate is observational, not a synchronized recording.
Keep padding for the reproduced control timeout; do not report it as a resume fix.

Active read-only clock sample, 2026-11-23: the owner left Apple Music playing.
Three samples reported PLAYING and RelTime 0:00:04, 0:00:05 and 0:00:06 over
2.07 seconds. AbsTime was NOT_IMPLEMENTED and TrackDuration was 0. Immediately
afterward, the current generation had submitted 1,400,960 PCM bytes, equivalent
to 7.94 seconds of stereo S16LE/44.1 kHz audio; local PCM queue and HTTP unread
bytes were both zero. This supports downstream backlog, while the coarse position,
non-simultaneous observations and absent DAC timing prevent assigning an exact
acoustic delay or attributing the entire lyrics lag to it. Coarse playback progress
is available; precise downstream-clock feedback remains absent.

Keep settings fixed while investigating supported formats/latency controls
read-only. Correlate the available position counter with source timestamps and
independently observed audible/lyrics timing before treating it as a playback
clock. The owner's unchanged 2-3-second alignment lag remains a failed result.

Rejected WAV evaluation: after FLAC's audible-latency failure, a bounded supervised
WAV path was tested using pinned FFmpeg. Off-device paced silence/music decoded
sample-exactly, with a 78-byte header, 176,400 PCM bytes per second, unknown RIFF/data
length sentinels and a 64 KiB HTTP read in about 382 ms. The configured speaker's
GetMediaInfo timed out, Start took 3042 ms, and its cleanup query timed out too.
After local HTTP closed, a read-only query confirmed STOPPED. This failed hardware
evaluation was removed from production configuration; `audio.codec: wav` is not
a supported setting. Further work retains FLAC and evaluates verbatim subframes.

Verbatim FLAC controlled comparison, 2026-11-23: compressed silent FLAC with
65536-byte padding and 0.54-second prebuffer remained TRANSITIONING after nine
seconds. With only the encoding changed to reference FLAC verbatim, repeated
trials first reported PLAYING 873 ms and 855 ms after the first PCM. A trial with
0.1-second prebuffer reported PLAYING at 872 ms, providing no improvement, so
the configured startup target remains 0.5 seconds. RelTime advanced 1/2/3 seconds
at about 1.9/2.96/4.02 seconds of submitted PCM; owned Stop succeeded. The first
verbatim trial had 151,552 initial bytes and Start completed in 95 ms.

These silent probes changed transport only on the already stopped configured
speaker and did not change volume. They verify renderer progress with verbatim
audio, not audible onset, source-clock agreement or lyric alignment. The private
Windows configuration now selects `audio.flac_encoding: verbatim`; padding remains
65536, startup 0.5 seconds and receiver offset -1.0. The last owner-observed
2-3-second lyrics lead belongs to the compressed mode; its failed record remains.
An iPhone listening check of verbatim is pending. Full Docker race/C harness tests
pass. Two-session end-to-end runs pass for compressed (178,224 bytes) and verbatim
(1,769,472 bytes), including failed-Play recovery and owned Stop; the compressed
test records the expected reset EOF. Production build, supervisor smoke, Go vet
and Compose pass. Windows preparation imported the new dependency runtime;
reference FLAC 1.5.0 and private configuration validation pass.

Actual iPhone verbatim retry: the owner restarted F5 and began Apple Music.
First PCM arrived 856 ms after FLUSH, prebuffer took 504 ms and Play acknowledgement
took 89 ms. Local queue was zero, with no overruns/retries. Active read-only
RelTime 16/17/18 seconds corresponded to 17.161/18.111/19.077 seconds of submitted
PCM, with zero PCM queue and HTTP unread bytes. Acoustic/lyrics feedback remains
pending; these coarse positions do not establish sample-accurate alignment.

The subsequent real pause/resume FAILED: initial verbatim playback progressed for
about 17 seconds, but repeated resume entered 14 or more recoveries after HTTP
reset/broken-pipe errors within 70 ms of starting. Source Stop cleaned up in
206 ms. Revised HTTP probe-close handling now honors disconnect grace;
this failure remains in the qualification record. It prevents a source-qualification
pass despite the earlier renderer progress.

Owner listening feedback: latency seems improved with verbatim FLAC, but pausing
and resuming skips ahead a few seconds. This is subjective latency improvement
with failed resume continuity. The owner did not explicitly confirm lyrics
alignment, so it is not marked passed. The observed recovery loop is a candidate
cause of the skips, not proof of every lost audible interval.

HTTP correction implemented: non-timeout errors from stream Write/Flush use the
same reconnect grace as request-context disconnection. Broken-pipe/reset tests
verify exact-byte reconnect without generation reset; timeout and retention
failures still fail promptly, and continued production without a reader still
raises one recovery after grace expires. The full revised Docker test image
passes all Go race/C harness tests and two-session runs in both FLAC modes with
178,224/1,769,472 valid bytes, no reported errors, failed-Play recovery and owned
Stop. Windows Stop/Prepare installed the new binary successfully. Private offset
remains -1.0 and startup stays 0.5. Press F5 and repeat the same pause/resume; do not claim
the audible skipping fixed from these tests alone.

Post-correction connection failure, 2026-11-23: the owner restarted F5, saw the
receiver in the iPhone picker, then saw a spinner and failed connection. Service
readiness remained true and state idle, with no external RTSP connection log.
During an actual retry, a read-only IPv4/IPv6 header trace on the selected WSL
interface saw LAN mDNS traffic but no remote TCP 5000 SYN. The advertisement
contained the expected SRV port 5000 and configured IPv4 address, no AAAA record;
a fresh known-answer PTR query was observed from a LAN client.

The three scoped Hyper-V rules matched. There were no old managed distributions
running, one Avahi responder and no Linux nftables INPUT filters. Restarting only
this project's dedicated WSL runtime, after graceful stop and followed by the
normal Windows Node launcher, reproduced the failure. No host network or firewall
settings were changed. These observations do not yet locate where connection
traffic is lost, and service readiness is not a successful source connection.

The agent has left the bridge running through the normal Windows Node launch
path; the VS Code F5 configuration is unchanged. The next check asks the owner
to open the configured LAN address on HTTP port 8090 in iPhone Safari, separating
general LAN reachability from AirPlay handling. Keep audio settings fixed.
The tested HTTP reconnect correction still awaits a successful source retry and
audible pause/resume validation; the earlier subjective latency improvement and
skipped-audio failure remain part of the record.

The source timing log reported 1000 ms effective latency, -1000 ms offset and
200 ms backend lead, identifying this source's negotiated 2-second schedule.
The validated offset range now extends to -1.5..0.0, default still 0.0. For this
source, -1.5 would leave 500 ms effective timing and about 300 ms before early
release, reducing packet-retransmission margin. -2.0 would leave zero and is not
accepted. Private Windows remains -1.0 pending the first listening comparison;
no acoustic gain from the new permitted value has been tested or claimed.

## Setup to record before acceptance

| Field | Observed value |
| --- | --- |
| Sonos model / firmware / S1 or S2 | Owner selected Beam; generation/firmware/S1 or S2 not provided |
| Source device / OS / music application | iPhone / iOS version and model pending / Apple Music |
| Linux host / kernel / Docker Engine / Compose | Not provided for deployment |
| Receiver mode | Classic; iPhone Apple Music decoded, iOS version pending |
| Shairport | 5.6.3, `7ce90d89529dd760488f20592a7cbff626672f6c` plus visible adapter patch |
| Codec | FFmpeg Debian `7:7.1.5-0+deb13u1`, live stereo S16LE 44100 -> FLAC |
| FLAC encoding | Default compressed; private Windows verbatim via reference FLAC `1.5.0+ds-2` |
| Local test host | Windows 11 amd64, WSL 2.5.10 mirrored, kernel 6.6.87.2; Docker Engine 29.9.3; Node 24.18.0 |
| Startup buffer experiment | Initial: 2 seconds; current: 0.5 seconds. Owner reports almost immediate pause, 2-3-second resume; not formally timed |
| Receiver latency-offset experiment | Default 0.0; private Windows trial -1.0 seconds. Acoustic result pending |
| FLAC header padding | Default 8192 bytes; private Windows 65536. Control timeout fixed in probes; owner reports no audible-startup improvement |
| Lyrics/audio alignment | FAILED: owner reports Apple Music lyrics consistently 2-3 seconds ahead during playback |
| Group support setting / topology | Not provided |

Keep actual UUIDs, IPs, source identifiers, logs and packet captures in ignored
`artifacts/` or private notes. Summaries committed here must use synthetic IDs.

## Build and configure

For Windows, use [WINDOWS.md](WINDOWS.md) and the F5 launch configuration. The
receiver starts in a dedicated WSL distribution built from the pinned Docker image.
Readiness, Windows localhost status, graceful stop, forced debugger stop and child
reaping were tested. WSL SSDP returned no rooms; native Windows discovery succeeded.
These runtime checks alone are not evidence of speaker-to-host HTTP reachability.
Use `scripts/windows.ps1 -Action Status` in place of the Compose status commands
below, and `-Action Stop` / F5 for stop/start. Run the same listening/disruption matrix.

These commands are for the native Linux deployment host, from the repository.
Replace `eth0` with the interface reported by `ip -4 address show`.

```sh
cp config.example.yaml config.yaml
ip -4 address show
docker version
docker compose version
docker compose build
docker compose config --quiet
docker compose run --rm bridge discover --interface eth0
```

Set `network.interface`, `network.lan_address`, and `target.uuid` in config.yaml.
Optionally set `target.bootstrap_ip`. Leave mode classic. Keep group support false
unless the existing group is intentional. Address/UUID discovery is not proof of
audio. Run diagnostics before starting, then start:

```sh
docker compose run --rm bridge doctor --config /etc/bridge/config.yaml
docker compose up -d
docker compose exec bridge bridge status --config /etc/bridge/config.yaml
docker compose logs --tail=100 bridge
```

## Receiver and first playback, milestones 1 and 2

The HTTP correction has passed full tests and Windows preparation. Press F5 and
repeat the listening run at offset -1.0 and startup 0.5. For that run,
confirm Status reports
`flac_encoding: verbatim`. Play identifiable
music, pause, then resume. Measure source action to first/last audible sound for
each action and save the timing logs. Match `RTSP FLUSH received` and `output FLUSH
submitted` using `unix_ms`; record `callback_elapsed_ms`, `lock_wait_ms` and the
bridge Stop-completion timing separately. In a second terminal while playing, run:

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Status
```

Listen for at least 20 seconds before judging the lyrics offset, then pause and
resume repeatedly. Record button-to-first-sound, button-to-silence and ongoing
lyrics lead separately. A reported PLAYING state alone is not a pass. Keep offset,
padding and startup target unchanged for this comparison, then run the longer
acceptance matrix if the listening check succeeds.

For resume, record `generation_first_pcm_at`, `generation_startup_ready_at` and
`generation_play_acknowledged_at` from Status. Compare logs `since_first_pcm_ms`
and `since_startup_ready_ms` with the independently measured source-action-to-sound
interval. Do not count time spent paused as startup latency.
Record the configured latency offset with each trace. Include timestamped RTSP
RECORD when present; absence of another RECORD alone does not indicate failure.

For a controlled padding comparison, stop debugging, change only
`audio.flac_header_padding_bytes` in `config.windows.yaml` between `8192` and
`65536`, then press F5. Keep offset, startup target, source material and volume
fixed. Record GetMediaInfo, startup-ready-to-Play-ack, audible resume, subsequent
transport state and dropouts for each run. A quick Play acknowledgement alone
does not pass the test.

Reproduce the dedicated test without contacting hardware, using pinned Docker
dependencies from the repository root:

```powershell
docker build --target test -t shairport-sync-sonos:test .
docker run --rm --network none shairport-sync-sonos:test go test -race -count=1 -run TestRealFFmpegSilentHeaderPadding -v ./internal/audio
```

Report any adapter disconnect warnings, even if playback appears to recover.

1. On the actual source, find the persistent receiver name. Record the source OS,
   app and selected mode, and whether connection succeeds.
2. Start at low source and speaker volume. Play identifiable continuous music.
   Observe decoded frames and HTTP bytes separately from listening.
3. Measure source-start to first audible sound with an external recording or
   stopwatch, documenting the method and uncertainty. Encoder first_output_millis
   does not measure sound emitted by the speaker.
4. Listen for at least 30 minutes. Record every unexpected pause, discontinuity,
   recovery, and unsupported source behavior. A passing HTTP request is insufficient.

Optional explicit synthetic test, after selecting a configured target:

```sh
docker compose exec bridge bridge synthetic --config /etc/bridge/config.yaml --seconds 30 --confirm-target
```

## Four-hour run and disruption matrix, milestones 3 and 4

Run continuous source music for at least four hours and collect local metrics
every ten seconds. Run this in a second terminal; raw data remains ignored.

```sh
mkdir -p artifacts
docker compose logs -f --no-color bridge > artifacts/bridge.log &
log_pid=$!
for sample in $(seq 1 1440); do
  date -u +%FT%TZ >> artifacts/occupancy.jsonl
  docker compose exec -T bridge bridge status --config /etc/bridge/config.yaml >> artifacts/occupancy.jsonl
  docker stats --no-stream --format '{{.MemUsage}} {{.CPUPerc}}' "$(docker compose ps -q bridge)" >> artifacts/resources.txt
  sleep 10
done
kill "$log_pid"
```

Record elapsed wall time too, since command duration makes this collection longer
than four hours. Inspect encoder queue duration/high water, HTTP unread bytes,
heap/RSS and recovery count trends. Retained FLAC history normally fills its ring;
it is not evidence of drift. Musical silence is not a dropout. A normal track
change is not an intentional stream reset unless the source emits a flush.

| Test | Exact action | Required observation | Result |
| --- | --- | --- | --- |
| Endurance | At least four hours of continuous actual music | No unexplained gaps; bounded memory/occupancy; record all failures | UNVERIFIED |
| Startup and lyrics alignment | Observe play-to-sound and lyrics/audio during continuous music with unchanged settings | Record acoustic delay independently of Play acknowledgement | Compressed baseline FAILED, lyrics 2-3 seconds ahead. Verbatim latency subjectively improved; lyrics not explicitly confirmed |
| Verbatim resume continuity | Repeat pause/resume after HTTP grace correction | No skipped music or recovery loop; record lyrics separately | Prior run FAILED with skips. Owner reports single-room setup works perfectly on Nov24; counted repeat/lyrics checks still UNVERIFIED |
| Start/stop | Repeat source play and stop 20 times | Fresh URL/session; no old music returns | UNVERIFIED |
| Pause/resume | Repeat source pause/resume 20 times, including 30-second pause | Predictable lifecycle, no inferred silence pause | UNVERIFIED |
| Seek/skip | Ten rapid skips and ten seeks during music | Old audio cleared by ordered transport reset; measure residual Sonos buffer | UNVERIFIED |
| Source loss | Disable source Wi-Fi during playback, restore, reconnect | Clean session cancellation; fresh source action works | UNVERIFIED |
| Speaker restart | Power-cycle only the configured speaker during playback | Receiver stays visible; bounded recovery; no different-room fallback | UNVERIFIED |
| HTTP interruption | Briefly unplug/reconnect bridge Ethernet while source continues if topology permits | Bounded recovery or explicit clean failure; no repeated unowned Play | UNVERIFIED |
| Container restart | `docker compose restart bridge` | Children reaped, no stale audio; explicit reconnect works | UNVERIFIED |
| Identity recreation | `docker compose down` then `docker compose up -d`, preserving volume | Identical advertised receiver name/identity | UNVERIFIED |
| Takeover | Select another source in Sonos app while AirPlay sends | Bridge relinquishes; no subsequent automatic Stop/Play/volume over new source | UNVERIFIED |
| Sonos pause | Pause/stop in Sonos app without changing URI | No automatic repeated resume; fresh source session required | UNVERIFIED |
| Volume/mute | Change source level, mute/unmute, reconnect at source maximum | First apply <=60, no double attenuation; intended later changes and mute work | UNVERIFIED |
| Group coordinator | With group enabled, change coordinator using Sonos app | Re-resolve, ownership validation before mutation, group balance preserved | UNVERIFIED |
| Web multi-room destinations | Enable two rooms in web setup and select each from independent sources | Correct room routing, separate sessions, no unintended group playback | UNVERIFIED |
| Web endpoint removal/recreation | Disable an active room; re-enable and recreate container preserving state | Owned cleanup, other endpoint unaffected, stable receiver identity | UNVERIFIED |

Do not change host firewall/network rules automatically to manufacture an outage.
For interruptions, record start/end times and distinguish the expected interruption
from a subsequent spontaneous failure. If FLAC behavior fails on this firmware,
record request headers/framing privately before introducing any isolated compatibility
option or evaluating another codec.

## Acceptance rule

Milestone 2 requires actual 30-minute audible source-to-speaker playback. Milestone
4 requires the four-hour trace and disruption results on the named setup. Simulator,
SOAP, build, C harness and codec results are off-device evidence only. Update
docs/STATUS.md after observations; never mark these rows passed from automated tests.
