# Audio and HTTP delivery

The receiver format is signed 16-bit little-endian PCM, two channels, 44,100
frames per second. A frame is four bytes. FFmpeg runs directly as a supervised
child process for the default `audio.flac_encoding: compressed` mode, reads
`s16le` from stdin, and writes native FLAC to stdout. Status reports
`flac_encoding`. Compression level zero favors predictable CPU cost. The raw input
format, sample rate and channel count are explicit. `-probesize 32 -analyzeduration 0`
limits input probing, and `-flush_packets 1` flushes encoded packets promptly.
The alternative `verbatim` mode uses the pinned reference FLAC encoder with the
same supervised process, bounded buffers and ownership/reset lifecycle. Neither
process uses a shell, audio device or network input.

| FLAC encoding | Encoder | Payload behavior |
| --- | --- | --- |
| `compressed` (default) | FFmpeg | Lossless compression, content-dependent byte rate |
| `verbatim` | Reference FLAC 1.5.0 | Verbatim subframes, typically near the PCM byte rate |

Verbatim encoding follows the failed real-device latency/lyrics-alignment result
with compressed FLAC. It tests renderer buffering with more audio bytes available
per unit of time, while keeping the same FLAC wire format and unchanged PCM.
The reference encoder disables constant and fixed predictor subframes, uses
`--max-lpc-order=0 --no-mid-side --blocksize=1152`, and takes header padding from
the same validated setting. Lossless removal of unused low-order bits remains
possible, so this is not a universal constant-bitrate guarantee. No automatic
fallback or periodic sample dropping is introduced. Controlled silent repeat tests
reached PLAYING at 873/855 ms from first PCM with progressing RelTime and successful
owned Stop; compressed silence stayed TRANSITIONING through nine seconds. A
0.1-second prebuffer did not improve the result, so 0.5 seconds is retained.
These verify renderer progress; iPhone audible/lyrics alignment remains pending.
The subframe-disable switches are upstream testing options verified in the
[pinned FLAC CLI source](https://github.com/xiph/flac/blob/1.5.0/src/flac/main.c#L207).
The [documented LPC/order and block settings](https://xiph.org/flac/documentation_tools_flac.html)
and pinned [unused-bit handling](https://github.com/xiph/flac/blob/1.5.0/src/libFLAC/stream_encoder.c#L3592)
explain why this remains lossless without promising an identical rate for every input.

`audio.flac_header_padding_bytes` selects FFmpeg's `-metadata_header_padding` or
the reference encoder's `--padding`, validated from 0 through 65536 bytes;
default 8192.
The private Windows profile uses 65536 after controlled silent tests on the
configured speaker reproduced a GetMediaInfo stall with 8192 and fast responses
with 65536. A larger valid FLAC PADDING metadata block supplies initial bytes
even when silence compresses very small. It adds no audio samples or audible
silence. The exact Sonos internal read threshold is not established. Subsequent
iPhone Play-ack timings improved, but the owner reports no apparent audible-startup
gain and lyrics consistently 2-3 seconds ahead during playback. Padding fixes the
reproduced control stall; audible latency and lyrics alignment remain failed.
Changing the FLAC encoding changes neither audio samples nor the meaning of this
padding. The failed WAV experiment is recorded in [HARDWARE-TESTS.md](HARDWARE-TESTS.md);
WAV is not a production option.

`internal/audio` copies submitted blocks into a bounded queue. Admission never
waits for Sonos, HTTP, or FFmpeg. It rejects incomplete stereo frames and fails
the generation on overflow. Queue accounting includes the block currently being
written to the process pipe. OS pipe capacity and FFmpeg's internal codec buffers
are additional bounded storage; the queue metric does not include those buffers.
FFmpeg stderr is continuously consumed with only the last 8 KiB retained.
Cancellation kills and reaps the process. A watchdog fails input/output stalls;
an incomplete codec block during idle does not count as a stall. Idle silence is
audio and does not imply pause.

Each generation gets a cryptographically random 192-bit HTTP path. Its byte ring
retains at most the configured capacity. The initial codec header stays available
until ordinary eviction. One active GET reader can consume the stream
indefinitely; consumed history can be evicted without changing the bytes emitted
to that reader. If an active reader falls behind the retention window, the
producer gets an explicit failure. Before the first reader, overflow also fails
explicitly so the service never serves a stream whose codec header was lost.

Both modes use opaque `.flac` URLs, `Content-Type: audio/flac`, `Cache-Control: no-store`, and
`Accept-Ranges: none`. No finite content length or seek capability is advertised.
Go's HTTP/1.1 server sends chunked transfer framing. HEAD returns metadata without
attaching a reader. A `Range: bytes=0-` header is ignored and returns 200 with the
complete retained stream starting at byte zero. Other ranges return 416. Other
methods return 405. A concurrent GET returns 409. A reconnect before header
eviction starts at byte zero; after eviction it receives 409 and raises a fresh
generation requirement. No header is prepended to arbitrary encoded offsets.
Reconnects can therefore require an ownership-checked Sonos reset and a fresh
encoder. An expired opaque URL returns 404. Reset checks ownership and marks a
controlled interruption before aborting old HTTP, then sends Stop SOAP and waits
for confirmed Stop before allowing replacement playback. Keeping an old starved
HTTP read open until Stop returns can stall the renderer's control path.

The padding profile preserves these truthful HTTP rules: unknown content length,
chunked transfer, no seeking, and an unknown FLAC total sample count. Padding is
charged to the existing encoded ring and is not a new unbounded buffer. After a
0.5-second silent prebuffer, tests verify that a 64 KiB HTTP read completes while
input is still live and that decoded PCM is sample-exact. See
[HARDWARE-TESTS.md](HARDWARE-TESTS.md) for the isolated test command and reproducible
8192/65536 device comparison. A fast media query or Play response is not evidence
of sound or a fully started renderer.

Each HTTP write has a deadline. No audio client can allocate an unbounded queue.
When a reader disconnects, a grace period equal to the write timeout allows a
quick reconnect. If audio production continues without a reader beyond that
period, the stream reports a recoverable disconnect exactly once. An idle source
does not trigger this recovery; later audio production can trigger it. Reconnect
and generation retirement cancel the timer.
Non-timeout Write/Flush disconnects, including broken pipe and connection reset,
use this same grace path. Previously they reported an immediate generation error,
which the real speaker's short probe connections turned into a recovery loop.
Regression tests verify byte-exact reconnect without reset; actual write timeouts
and retention loss still fail, and grace expiry still detects ongoing production
with no reader. The owner reports improved latency but skipped audio on resume
before this correction; the new behavior needs the repeated listening test.
Measured values include submitted PCM bytes, queued PCM duration, PCM high-water
mark, encoded bytes, encoded retention high-water mark, active HTTP clients,
HTTP bytes, reconnects, overruns, and time to first encoded output. These values
describe local work and socket writes, not the speaker's audible playback clock.
There is no drift controller or invented Shairport downstream-delay callback.

Sonos documents that buffered audio duration depends on encoding and bitrate.
That makes downstream buffering relevant, but does not identify the exact delay
in this run. See [Sonos playback processing](https://docs.sonos.com/docs/playback-on-sonos).
The pinned Shairport receiver also explains that an output without accurate
device timing controls only delivery into the next stage; later processing is
outside its synchronization loop. See [pinned synchronization limits](https://github.com/mikebrady/shairport-sync/blob/7ce90d89529dd760488f20592a7cbff626672f6c/README.md#synchronised-audio).
This bridge has no precise Sonos playback-clock feedback. Faster SOAP responses,
TCP delivery and local queue occupancy cannot prove that lyrics match audible audio.
An active read-only sample did expose coarse progress: PLAYING with RelTime
4/5/6 seconds over 2.07 seconds, AbsTime NOT_IMPLEMENTED and TrackDuration 0.
Status immediately afterward showed 7.94 seconds of submitted PCM, zero PCM queue
and zero HTTP unread bytes. This supports downstream backlog, not an exact DAC
position or proof of the whole lyrics lag. Further clock comparison keeps settings
fixed and correlates this position with source timing and acoustic observation.

The FLAC codec test encodes a deterministic stereo signal with actual FFmpeg, checks
that FLAC audio bytes appear before stdin closes, decodes it back to PCM, and
compares every byte. This establishes format and sample continuity off-device.
It does not establish that a particular Sonos accepts indefinite chunked FLAC,
its actual buffering latency, or audible output. Those remain hardware tests.

`TestReferenceFLACVerbatimPacedHTTP` passes under the race detector with silence,
full 16-bit music-like input and input with zero low-order bits. All three decode
sample-exactly. Analysis confirms 39 frames containing 44,100 samples, only
verbatim subframes, blocks no larger than 1152 samples, frames below 32 KiB and
unknown STREAMINFO total samples. With 65536-byte padding, silence and full-depth
input each produce 242,418 bytes in one second; low-bit-depth input produces
154,296 bytes. First actual HTTP audio appears around 55 ms and 104 ms respectively.
These are local synthetic measurements, not audible speaker latency. Reproduce:

```powershell
docker build --target test -t shairport-sync-sonos:test .
docker run --rm --network none shairport-sync-sonos:test go test -race -count=1 -run TestReferenceFLACVerbatimPacedHTTP -v ./internal/audio
```

Protocol references: [FFmpeg formats](https://ffmpeg.org/ffmpeg-formats.html)
documents the native FLAC muxer and `flush_packets`;
[FFmpeg protocols](https://ffmpeg.org/ffmpeg-protocols.html) documents pipe input
and output. See DEPENDENCIES.md for the pinned build, and HARDWARE-TESTS.md for
device qualification.
