# Receiver IPC version 1

The receiver connects to the bridge's Unix stream socket. The socket is local to
the container and is not persisted. The listener must restrict socket permissions
to its service account. One connection carries one source session. A new prepare
creates a random nonzero 64-bit session ID and generation 1. All callbacks use one
mutex, including PCM, flush, volume and stop.

Each record has a 64-byte header followed by exactly `payload_length` bytes. Header
integers use unsigned big endian encoding. PCM uses interleaved signed 16-bit
little endian samples, left then right, at 44100 Hz. These are different byte orders
deliberately. Payloads are bounded at 65536 bytes; records at 65600 bytes.

| Offset | Bytes | Field |
| --- | --- | --- |
| 0 | 4 | ASCII `SASB` |
| 4 | 2 | Version, 1 |
| 6 | 2 | Record type |
| 8 | 4 | Payload length |
| 12 | 4 | Sample rate, 44100 |
| 16 | 8 | Session ID |
| 24 | 8 | Generation |
| 32 | 8 | Sequence within generation |
| 40 | 8 | Source RTP timestamp, zero extended from upstream uint32 |
| 48 | 4 | Stereo frame count, nonzero only for PCM |
| 52 | 2 | Channels, 2 |
| 54 | 2 | Sample bits, 16 |
| 56 | 8 | Upstream requested playtime in nanoseconds |

Record types: 1 PREPARE, 2 START, 3 PCM, 4 FLUSH, 5 STOP, 6 ERROR,
7 VOLUME. PREPARE and START declare the fixed format. Upstream 5.6.3 has no
separate start callback, so prepare emits both records. Its configure callback
validates the selected format. PREPARE has sequence 0; START has sequence 1.
Subsequent records increment sequence monotonically. A FLUSH advances generation
by one and resets sequence to 0. START then opens that generation at sequence 1.
The application must invalidate old audio, URLs and asynchronous completions.
STOP terminates the connection. A new prepare is a new source session; ordinary
connection loss cannot reconnect automatically as if it were a new user action.

PCM payload length must equal `frame_count * 4`. Untimed generated PCM uses zero
timestamp and playtime. Zero is also a valid wrapping RTP timestamp; timestamps
are diagnostic and do not establish physical Sonos playback position. ERROR has
a short UTF-8 diagnostic payload. VOLUME has eight bytes: signed big endian int32
attenuation in hundredths of a decibel (-3000 through 0), followed by uint32 mute
(0 or 1). Lifecycle records have no payload. Track metadata is not in this
protocol and cannot cause a reset. The output API does not expose a distinct
source-pause callback; flush/stop behavior needs qualification per source.

Readers must accumulate partial headers and payloads with exact-length reads.
Unsupported versions/types, impossible formats or lengths, inconsistent frame
counts, sequence gaps, unexpected generations and partial EOF reject the session.
Never allocate based on an unchecked incoming length. Disconnection is an explicit
discontinuity that cancels the current generation. Stale session or generation
records and completions cannot revive retired playback.

The C backend uses no unbounded application queue. Its AF_UNIX socket requests
SO_SNDBUF=65536; Linux accounts up to roughly twice that request. Every record uses
one nonblocking sendmsg while holding the ordering mutex. A full queue, partial
write or disconnected reader closes the connection, emits a local error and
marks is_running failed. This favors an explicit failed session over dropped
frames hidden inside apparently continuous audio. No callback waits for a socket
to become writable, an encoder, HTTP or Sonos. Only prepare reconnects. The bridge
must bound its own decoded and encoded queues independently.

On FLUSH, the Go session stops the old encoder and starts a new bounded generation
while an asynchronous owned Sonos Stop runs. IPC parsing/encoding continues during
that wait; new playback must wait for confirmed Stop. Additional flushes supersede
only the waiting generation. Source Stop or disconnect cancels and joins the reset
and cleans up the original owner. No wire format or ordering guarantee changes.

The patched RTSP handler logs FLUSH reception with `unix_ms`. The C backend logs
successful FLUSH submission with its generation, `unix_ms`, `callback_elapsed_ms`
and `lock_wait_ms`. Submission time uses wall clock for correlation; callback and
lock durations use monotonic time. These distinguish handler-to-adapter delay,
adapter lock delay, and subsequent Go/Sonos work. They do not reveal
the time the user pressed pause or when the speaker became silent. Logs include
no RTSP headers or authentication material.

Delay and statistics callbacks are NULL. We have no accurate measurement of the
Sonos DAC queue or hardware clock. Socket queue depth and source playtime must not
be presented as audible delay.

The backend advertises a native volume range and hardware mute to Shairport,
which avoids applying a second software attenuation. The pinned player.c treats
mute callback result 0 as success even though an audio.h comment says otherwise.
The bridge maps this range to Sonos 0 through 100 and caps a new session's initial
volume at 60. Duplicate startup volume callbacks retain that cap through a flush;
a changed source volume may subsequently select the full range. The backend
begins at -1800 hundredths of a dB. This policy needs real-source qualification.
