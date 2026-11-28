Mission and agreed scope
Build a dependable, self-hosted utility that advertises an AirPlay audio destination and plays the received music through an existing Sonos speaker. Run it with Docker Compose. Use Shairport Sync for AirPlay reception and implement our own Sonos streaming, session management, and recovery.

The owner has already tried AirConnect and found it unreliable. Reliability is the reason for this project. Do not substitute an AirConnect wrapper or recommend AirConnect as the finished solution.

Version one has one persistent AirPlay destination mapped to one configured Sonos room. Support the room's existing Sonos group only when enabled. Prioritize continuous stereo music, predictable controls, and recovery. A measured startup buffer is acceptable. The exact Sonos model, firmware, source device, and Docker host are not yet known; make these configurable and record them during hardware validation.

Defer video lip-sync, synchronization with unrelated AirPlay speakers, automatic group creation, multiple independent sessions, DSP/EQ, cloud accounts, a large web UI, and firmware modification. This service uses Sonos's existing local playback capability.
How to work

- Start implementing after a concise plan. Do not stop with architecture documents, empty interfaces, or a scaffold.
- Make routine implementation decisions autonomously. Record material decisions and evidence in short documents.
- Complete everything possible without hardware. If hardware or LAN access is missing, provide exact test commands and mark those checks unverified. Never invent a successful discovery, AirPlay connection, or audible playback result.
- Distinguish implemented, tested with a simulator, and verified on real hardware. A successful build, SOAP response, or HTTP request does not prove audible playback.
- Keep changes focused, preserve existing user work, and maintain a short docs/STATUS.md with completed milestones, known failures, and the next concrete task.
- Keep credentials, pairing material, personal device identifiers, and raw captures out of Git. Use synthetic identifiers in fixtures. Do not use em dashes in project prose.
  Default implementation choices
  Use these defaults unless a concrete technical finding justifies a change:
  Area Default
  Bridge service Go, with standard networking/HTTP facilities and explicit cancellation
  AirPlay receiver Shairport Sync, built from a pinned upstream revision
  Receiver integration Small C output-backend patch, kept separately from upstream source
  Audio encoding Existing codec implementation; a supervised FFmpeg process is acceptable initially
  Deployment Docker Compose on a native Linux Docker Engine host
  Network Host networking for the initial LAN deployment
  Initial output One fixed stereo format; start evaluation with 16-bit, 44.1 kHz FLAC
  Configuration Validated YAML plus a documented example
  Administration CLI and structured logs first; local status/health endpoints

Choose actual supported dependency versions during implementation. Pin the Go toolchain, container base, Shairport Sync, NQPTP when used, and codec dependencies. Record exact revisions and build options in docs/DEPENDENCIES.md. Never invent a tag, digest, build flag, or configuration field. Do not use floating latest, master, or rolling dependencies in the delivered build.

Shairport supports classic AirPlay and AirPlay 2, with source-specific limitations [R1, R4]. Implement an explicit receiver-mode setting and report the active mode. Qualify the mode used by the owner's source. If AirPlay 2 is selected, include and supervise a compatible NQPTP build. A classic-mode prototype is acceptable, but do not silently downgrade the configured mode after a timing-service failure.
Architecture
Keep four responsibilities separate in code:

1. Receiver adapter: accepts decoded PCM and lifecycle events from Shairport.
2. Audio session: validates format, owns bounded buffering, and manages encoding.
3. HTTP stream server: serves audio that the Sonos renderer fetches.
4. Sonos session controller: resolves the destination, serializes transport changes, and manages ownership and recovery.
   A single service process can own the last three. Avoid a distributed application or unnecessary message broker.
   Stable destination and Sonos discovery
   Persist a logical receiver name and identity independently of Sonos discovery. Identify the destination by Sonos UUID/UDN. Allow an IP address as a bootstrap hint; do not make mutable IP addresses or room names the sole identity.

Use SSDP/device descriptions and topology queries to resolve current addresses and the group coordinator. Derive service/control URLs from device descriptions. Cache successful discovery with bounded refresh and retry. A short Sonos discovery outage must not immediately unregister the AirPlay destination.

Define unavailable-speaker behavior: retain the configured receiver during brief outages, bound recovery, report destination availability separately, and terminate a failed session cleanly when its recovery budget expires. Never silently fall back to another room.

Do not automatically regroup speakers. When existing-group support is enabled, document that playback addresses that group. Resolve coordinator changes and revalidate ownership before any transport mutation.

If the configured room belongs to a group containing other rooms and existing-group support is disabled, refuse playback with an actionable explanation. Do not ungroup it or silently play through the whole group. A bonded stereo pair counts as one room.
Receiver integration and ordered audio
Inspect the pinned Shairport backend API before coding. Its stock pipe implementation provides raw audio without an output flush callback or downstream delay reporting [R2]. A temporary pipe prototype can prove the audio path; identify it as experimental and replace it before claiming reliable session handling.

Implement a minimal custom output backend using the actual upstream callbacks [R3]. Keep it as a small reproducible patch with a build-time applicability check.

Use a versioned, framed local IPC protocol over a Unix socket. Carry format declarations, prepare/start, PCM blocks, flush/reset, stop, and explicit errors/discontinuities. Include session identity, generation, sequence, frame count, format, and available source timestamps. Specify byte order, maximum record length, and behavior on partial reads, malformed records, and disconnects in docs/IPC.md.

Serialize lifecycle events and PCM ordering even if upstream callbacks run on different threads. Every queued block and control operation must belong to a generation. A reset advances the generation, and stale blocks/completions must be rejected.

The audio callback must not wait indefinitely on HTTP, Sonos, or an encoder. Use bounded queues and explicit overflow/disconnect behavior. Receiver metadata can inform volume and display, but a track-title change must not reset the audio stream. Never infer pause from silence.
Audio and HTTP delivery
Sonos fetches audio using HTTP and manages its own playback buffer [R5]. The stream URL must use an address the physical speaker can reach. Require a configured or verified LAN address; never advertise localhost, 0.0.0.0, a container-only hostname, or an unreachable container address.

Use one codec initially. FLAC is a supported Sonos format [R6], but continuous live-stream behavior must be verified on the actual device. WAV/PCM may be evaluated if FLAC fails. Do not implement several speculative codec paths. Document why the selected format works, including HTTP headers, transfer framing, and startup behavior.

Allocate a fresh opaque URL for each playback generation. Retire old requests and encoder state on reset. Implement truthful HTTP behavior: handle expected reconnects and headers; support byte ranges only for data actually retained; do not claim unsupported seeking. Any device-specific framing workaround needs an isolated compatibility setting and a reproducible test.

Keep encoded and decoded buffers bounded, including OS/socket and subprocess buffering where controllable. Measure buffer duration and high-water marks. Use a configurable startup target of a few seconds as an initial experiment, not a promised end-to-end latency.

If an encoder is a child process, consume its error output, detect stalls/exits, bound its input queue, and terminate/reap it on cancellation. Do not leave a shell pipeline as the lifecycle controller.
State, reset, and transport ownership
Implement explicit states: idle, prebuffering, starting, playing, paused, recovering, and stopping. Document allowed transitions and deadlines. Serialize all transport mutations per logical destination. Tag asynchronous requests and their completions with the session generation.

Use receiver events and observed Sonos state to distinguish intentional pause, source disconnect, downstream failure, and user takeover. Shairport supplies relevant lifecycle and volume metadata, but availability varies with receiver mode [R7]. Verify event behavior rather than assuming every sender emits the same sequence.

On a genuine flush/reset, invalidate local audio and the old HTTP generation. Audio already sent to Sonos cannot be recalled by clearing application memory. Implement and verify an ordered Sonos stop/reset/start sequence when required. Avoid racing STOP and PLAY requests or using arbitrary sleeps as the primary synchronization mechanism.

Before automatic recovery, Stop, or restarting playback, check that the target still belongs to this bridge session. If another user or application has selected a different source, relinquish ownership and cancel recovery. Do not automatically restore or overwrite somebody else's earlier playback.

A fresh user-initiated AirPlay playback session may acquire the configured destination. Automatic retries may resume only a session still owned by the bridge with a known recoverable interruption. The same current URI does not prove continued ownership: an unexplained Sonos pause/stop must not trigger repeated resumes. Require a fresh source playback action or an explicit documented policy. Preserve ownership through controlled generation resets while rejecting stale operations.

Keep recovery bounded with backoff and cancellation. Retry the failed stage where possible. A normal idle period, intentional pause, or unreachable speaker must not cause an endless whole-container restart loop.

Map AirPlay volume to Sonos volume deliberately, including mute. Avoid applying the same attenuation both in decoded audio and in Sonos. Preserve existing group volume relationships when group support is enabled. Never initialize a new connection at maximum volume.
Clock drift
Treat transient jitter and sustained clock-rate mismatch separately. Larger buffers can absorb a short interruption but cannot solve an indefinitely growing rate mismatch.

Instrument long-term occupancy before adding a drift controller. Use a proven resampler and small bounded corrections only when measurements establish the need. Do not use periodic audible frame drops as the normal policy.

Local queue depth and TCP acknowledgements are not Sonos's precise playback position. Do not implement Shairport delay/statistics callbacks with invented physical-speaker timing. Document which clocks and queues are actually measured. The receiver's AirPlay timing support does not establish synchronized downstream Sonos output [R1].
Docker requirements
Initial packaging
Prefer one Compose service containing the bridge, patched Shairport, and required local discovery/timing processes, with a real process supervisor. This keeps local audio IPC and timing shared memory in one container. Record startup ordering, readiness checks, child failure behavior, and shutdown ordering. A bare collection of background shell processes is insufficient.

Use a reproducible multi-stage build. Keep source patches visible in the repo. Preserve upstream licenses and record redistributed components. No build-time or runtime dependency on an inaccessible personal fork.

Use network_mode: host initially on native Linux. Do not add misleading ports: mappings to that service. Docker Desktop has a different host-network implementation and requires its own validation; do not claim it is either universally unsupported or equivalent to native Linux [R8].
Discovery and timing
Choose one documented mDNS implementation. If using Avahi with D-Bus, supervise the private instances and account for an existing host responder. Do not blindly mount the host D-Bus socket or start conflicting responders. Report interface, multicast, and port conflicts with actionable diagnostics.

Document mDNS, SSDP, AirPlay transport ports, the HTTP stream listener, and any event callback listener actually used. Support explicit LAN interface selection. Account for VPNs, multiple interfaces, guest-network isolation, and multicast filtering in diagnostics without automatically altering the host network.

AirPlay 2 NQPTP needs exclusive UDP 319/320 access and shares timing data with Shairport through POSIX shared memory [R9]. Match their revisions/interface versions, and verify the pinned build's local control socket/port requirements. Report conflicts with existing PTP services. If processes are later split across containers, explicitly share the appropriate IPC/shared-memory and local socket resources; host networking alone does not share them.

Use the minimum privileges demonstrated necessary by the pinned build. Do not default to privileged: true, a Docker socket mount, host PID namespace, or host IPC. Add capabilities only with a documented need. This network bridge should not need /dev/snd or host sound-server sockets; upstream examples using local audio hardware must be adapted [R10].
Persistence, health, and shutdown
Persist configuration, stable receiver identity, and any actual pairing/state files required by the chosen Shairport version. Verify real paths and settings from that version; do not invent a generic pairing database. Keep temporary sockets and session audio out of persistent storage.

Provide restart: unless-stopped, a graceful stop deadline, and correct signal handling/reaping for every child. If a required receiver/timing component fails, surface and recover that failure even if the bridge process is still alive.

Separate process liveness, service readiness, and target-speaker availability. Idle with no sender or active timing source is normal. An offline speaker is an availability issue, not automatically a process failure. Docker health status by itself does not restart an unhealthy container; implement the actual recovery path [R12].

Bind management/status endpoints to loopback by default. Bind the audio server to the configured LAN interface and use unguessable session paths. Runtime operation should remain local except for whatever the source device itself needs to obtain music.
Observability and useful commands
Implement a CLI with run, discover, doctor, and status. Provide a synthetic audio source for development that cannot accidentally start playback on an unconfigured device.

Use structured logs with component, logical target, session/generation, transition, elapsed time, error category, and retry count. Never log pairing keys or authentication material. Keep normal logs quiet; enable detailed diagnostics explicitly.

Track receiver connection, decoded audio arrival, buffer depth, encoding progress, HTTP clients/bytes, Sonos transport state, ownership loss, underruns/overruns, and recovery outcomes. Show startup-to-first-data timings separately from any measured audible delay. Receiver statistics are useful evidence, not proof of what the speaker emitted.

doctor should check configuration, component versions, bind conflicts, selected interfaces, receiver dependencies, target discovery/reachability, and whether the advertised HTTP address is plausible for the speaker. It must state which checks need a real source or speaker.
Milestones and acceptance
Milestone Deliverable and evidence 0. Bootstrap Buildable Go service; Docker/Compose; validated sample config; pinned dependencies; short architecture/IPC decisions; meaningful local tests.

1. Receiver Container advertises the intended identity and accepts audio with an identified format. Test actual source discovery and decode when available; otherwise mark them unverified.
2. First playback One real source streams to one real Sonos target for 30 minutes. Record model, firmware, source/OS, receiver mode, host, codec, startup observations, and failures.
3. Session correctness Ordered adapter, bounded buffers, fresh stream generations, ownership handling, volume, and clean pause/flush/reconnect behavior are implemented and tested.
4. Reliability Multi-hour playback and disruption tests pass on the declared setup; packaging, recovery, diagnostics, and limitations are documented.

Progress through all milestones that available access permits. Do not call milestone 2 complete based on a mock speaker. Do not call milestone 4 complete because tests passed quickly.

Milestones describe evidence levels, not hard implementation dependencies. Without hardware, continue implementing and testing session correctness and recovery; leave hardware acceptance pending.
Automated tests
Test behavior and invariants: partial/malformed IPC records, stale-generation rejection, flush/audio ordering, bounded buffering, cancellation, encoder failure, slow/disconnected HTTP consumers, request handling, SOAP errors, user takeover, and graceful shutdown. Test coordinator changes when existing-group support is implemented. A lightweight Sonos HTTP/SOAP simulator is appropriate for these failures, but it does not model real acoustic output.

Use synthetic audio and verify output format/frame continuity where meaningful. Run Go formatting, tests, race detection, container build, and Compose validation. Pin CI tooling. Build a second CPU architecture only when it can be checked; distinguish image build support from verified runtime support.
Hardware qualification
Maintain docs/HARDWARE-TESTS.md with exact versions, commands, date, and observed results. Cover:

- At least four hours of continuous music with occupancy and memory trends recorded.
- Repeated start/stop, pause/resume, rapid skipping/seeking, and reconnects, with no stale session resurfacing.
- Source disconnect, speaker restart, temporary HTTP/network interruption, and container restart.
- Stable identity across container recreation with preserved state.
- Manual Sonos source takeover and volume/mute behavior.
- Existing-group coordinator changes if group support is claimed.
  Record actual delays, dropouts, recovery outcomes, and unsupported combinations. Do not interpret musical silence as a dropout or hide a failure by excluding it from the report. Distinguish intended interruption from spontaneous failure.
  Repository deliverables
  Create README.md, compose.yaml, a multi-stage Dockerfile, example configuration, Go service/modules, Shairport adapter patch/build tooling, tests, CI, and focused documents for architecture, IPC, dependencies, hardware tests, troubleshooting, and status. Choose a clear layout rather than generating empty directories.

The README must explain prerequisites, configuration, build/start/stop/log commands, target selection, receiver mode, measured support, and troubleshooting. Its quick start must use files and commands that exist. Keep user setup short and put protocol detail in the technical documents.

The next agent should begin by inspecting upstream interfaces and current build requirements, recording pinned versions, and implementing the first vertical slice. If the current environment cannot run Docker or reach the owner's LAN, finish the buildable implementation and relevant off-device tests, then provide the exact remaining validation steps.
Primary references
These references informed this brief on 2026-11-23. Re-check them against the revisions actually selected. They are technical evidence, not authority to change the owner's requirements.

- [R1] Shairport Sync README: receiver features and downstream timing limitations.
- [R2] Shairport pipe backend: current raw-pipe semantics.
- [R3] Shairport output interface: integration callbacks.
- [R4] Shairport AirPlay 2 notes: source compatibility and timing dependencies.
- [R5] Sonos streaming basics: HTTP fetch and request behavior.
- [R6] Sonos audio formats: documented codec support.
- [R7] Shairport metadata events: lifecycle and volume event definitions.
- [R8] Docker host networking: native Linux and Desktop distinctions.
- [R9] NQPTP: timing ports, shared memory, and compatibility.
- [R10] Current Shairport Docker guidance: upstream container examples; adapt local-audio assumptions.
- [R11] SoCo playback implementation: reference for local Sonos control and URI handling.
- [R12] Docker restart policies: container exit/restart behavior.
