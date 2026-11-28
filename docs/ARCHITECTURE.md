# Architecture and decisions

## Process boundaries

```text
AirPlay source -> Shairport Sync + C output backend
                              |
                     framed local Unix socket
                              |
                 Go receiver protocol validator
                              |
                audio generation -> FFmpeg -> bounded FLAC ring
                              |                       |
                   Sonos controller                LAN HTTP
                              |                       |
                          Sonos renderer <------------+
```

The bridge is also PID 1 and owns D-Bus, Avahi, Shairport, and encoder child
processes. Each direct child is waited/reaped. Required child exit fails the
service; Compose `restart: unless-stopped` supplies process recovery. Offline
Sonos discovery does not fail the receiver or whole container. Docker health
status reports readiness but is not used as a substitute for an exit/restart path.

Startup validates configuration/interface and persisted identity, opens IPC and
HTTP, starts private D-Bus, waits for Avahi's bus state, then starts Shairport
and waits for its TCP listener. Shutdown cancels the active session, attempts an
ownership-checked stop for at most five seconds, and stops/reaps
Shairport, Avahi, and D-Bus in reverse order. Each child gets up to three seconds
before forced termination. HTTP retirement occurs after the ownership check and
before Stop SOAP; terminal cleanup also retires it if that check fails. Compose
allows twenty seconds.

The four code responsibilities are `internal/ipc` plus `adapter/`,
`internal/audio` plus `internal/bridge`, `internal/stream`, and `internal/sonos`.
No event broker, cloud account or separate persistent audio service is needed.

In web mode, `internal/webui` is the parent manager and runs up to 16 isolated
`bridge run` children, each with its own Shairport, encoder, IPC socket, listeners
and bounded session. The manager owns one shared private Avahi/D-Bus pair.
Persisted Sonos UUIDs reserve stable receiver state and port slots, including
disabled or omitted rooms; changing room selection preserves unchanged children.
Discovery excludes bonded satellites and invisible topology members, and the
controller rechecks room visibility before playback. Existing multi-room groups
are refused in this mode. Each enabled destination accepts an independent source;
there is no synchronization between destinations. Shutdown stops endpoint children
in parallel before shared discovery, within the web Compose 60-second deadline.
The diagram and session rules below apply separately to each endpoint.

## Session transitions

| Current state | Event | Next state |
| --- | --- | --- |
| idle | prepare/start | prebuffering |
| prebuffering | startup PCM target and encoded output available | starting |
| starting | SetURI/Play succeeds | playing |
| starting/playing | recoverable transport observation failure | recovering |
| recovering | bounded retry/observation succeeds | playing |
| playing | unexplained renderer pause/stop | paused, then stopping and idle |
| any active state | source flush | quiesce old producer; new prebuffering waits for owned Stop before starting |
| any active state | stop, disconnect, invalid IPC, exhausted budget | stopping, idle |

No silence detector exists. Metadata title changes are not reset events. The
output API does not have an independent pause callback, so sender-specific
flush/stop/resume behavior remains a hardware qualification requirement.

Receiver sessions and generations are validated independently from monotonically
increasing bridge generations. Each transport worker, encoder, URL, status update,
and completion belongs to one bridge generation. Reset cancels and joins the old
producer, then performs the owned Stop asynchronously. The new generation accepts
and encodes PCM while that Stop is pending, bounded by the existing queue/ring
limits. Its transport worker cannot acquire or play the destination until the
original Stop is confirmed. This keeps ordered receiver input moving while SOAP
waits without allowing overlapping playback.

The old HTTP request remains open through the ownership check. After that check,
the controller marks a controlled interruption and retires the old HTTP stream
before sending Stop SOAP. Keeping a starved stream open until Stop returns can
stall a renderer waiting for HTTP EOF; the simulator reproduces this dependency.
The controlled marker prevents our own EOF from masquerading as a user's Stop.
A lost Stop response can be retried by observing the already stopped state,
without issuing a duplicate Stop.

Rapid flushes replace only the generation waiting behind the same pending Stop.
They do not cancel the original owned cleanup or allow stale completions to play.
Canceled Start completions cannot publish a playing state for a retired generation.
Source Stop/disconnect cancels and joins the pending reset, retires the waiting
generation, and cleans up the original owner if the replacement never acquired it.
Controller serialization respects cancellation/deadlines; acquisition tracking is
read without waiting for a slow transport operation's lock.

## Ownership and recovery

A fresh prepare can acquire the configured destination. An ambiguous SetURI
reply records acquisition before sending; retries inspect current state and can
retry Play only while ownership remains demonstrable. They cannot overwrite a
different source. URI equality alone is insufficient after an unexplained pause
or stop. A controlled reset is the narrow exception preserving ownership across
our own stop. Topology is revalidated before transport mutations.

Startup retries use exponential backoff from 250 ms to two seconds within the
configured budget. Temporary destination observation failures keep the receiver
registered; observed recovery does not send gratuitous Play commands. Slow HTTP
consumers and late reconnects can trigger bounded owned generation resets.
Encoder failure, malformed IPC and queue overflow end the session explicitly.
They do not create endless retries of broken audio. Recovery cannot undo audio
already buffered inside Sonos.

## Bounded resources and clocks

The C socket requests 64 KiB send buffering. The Go IPC queue has at most 256
records and separately bounds payload bytes by `pcm_queue_seconds`; the encoder
has its own byte bound and at most 256 queued blocks. FFmpeg pipes and HTTP socket
queues add OS-controlled buffering. The encoded ring is limited by
`encoded_bytes`, and HTTP writes have deadlines. Total retained duration therefore
is not just the configured startup duration. No audio is persisted.

`audio.flac_header_padding_bytes` isolates a renderer compatibility profile:
0..65536 metadata bytes, default 8192, private Windows setting 65536. It uses
FFmpeg's real FLAC PADDING block, adds no audio samples and shares the existing
bounded ring. It does not invent a finite stream length or seeking support.
Controlled real silent probes reproduced blocked media queries at 8192 and fast
queries at 65536 with no other stream change. This supports the workaround on the
tested speaker; its exact internal read threshold is unknown. Subsequent iPhone
logs also show faster Play acknowledgement, which is not acoustic timing.

One additional receiver connection can wait during the previous session's owned
Stop. Its fixed byte ring allows `pcm_queue_seconds` plus 64 KiB for record headers;
overflow rejects that connection. It cannot interrupt the active session or grow
without bound. Further concurrent connections are rejected.

Status reports PCM arrival, queue occupancy/high water, encoder output, retained
and unread HTTP bytes, clients, resets/recovery and ownership loss. The retained
ring fills naturally; its capacity is not the current playback backlog. First
encoder-output timing measures local startup only. These metrics cannot locate
the speaker DAC clock. No fabricated Shairport delay/statistics callbacks or
periodic sample drops are used. Measure multi-hour occupancy before choosing any
resampler-based clock correction.

`receiver.latency_offset_seconds` is a separate, fixed scheduling adjustment,
validated from -1.5 through 0.0 seconds and defaulting to 0.0. It maps to Shairport's
`general.audio_backend_latency_offset_in_seconds`. In the pinned classic receiver,
the offset changes the RTP synchronization anchor used by the player to release
PCM; a negative value delivers it earlier to allow for downstream processing.
See the [pinned setting](https://github.com/mikebrady/shairport-sync/blob/7ce90d89529dd760488f20592a7cbff626672f6c/scripts/shairport-sync.conf#L89-L94)
and [classic synchronization code](https://github.com/mikebrady/shairport-sync/blob/7ce90d89529dd760488f20592a7cbff626672f6c/rtp.c#L445-L475).
This is not a drift controller, fabricated delay callback or guarantee of speaker
synchronization. It reduces the available retransmission window. The private
Windows -1.0 trial requires acoustic and dropout checks; the repository default
and bounded queue capacities are unchanged.
The observed iPhone source negotiates 2 seconds: current -1.0 offset gives
1000 ms effective timing, with 200 ms backend lead. A source-qualified -1.5 trial
would leave 500 ms effective timing and about 300 ms before early release. That
reduces retransmission margin further; it is not a general guarantee of reliable
delivery. -2.0 is rejected because it would leave this source no timing budget.

Status separately records first PCM, startup readiness and Play acknowledgement
for each generation. Generation age may include an intentional pause and is not
itself active startup duration. RTSP RECORD/FLUSH timestamps and adapter FLUSH
durations aid correlation but cannot replace a measured source action or acoustic
observation; a source can resume without sending another RECORD.

## Deliberate limits

Classic AirPlay only, native Linux LAN deployment first and IPv4. YAML/CLI mode
has one receiver and session; web mode supports up to 16 independent destinations.
AirPlay 2/NQPTP, DSP, lip sync, synchronized destinations, automatic group creation
and drift correction are not implemented. The owner has reported successful
single-room iPhone/Apple Music playback. Simultaneous web destinations, measured
acoustic timing and endurance still require hardware qualification.
