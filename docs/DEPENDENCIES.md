# Dependency lock and build evidence

Verified against upstream and package registries on 2026-11-23. Full image digests
are OCI index digests; Docker selects the requested architecture. Only the
architecture actually built and exercised is qualified by the status document.

| Component | Pin |
| --- | --- |
| Go | 1.27.4 |
| Go builder | `golang:1.27.4-trixie@sha256:f18c3d73a184fb0582828510722e723b63a93f7188d11dd223d9be6f6880e65d` |
| Debian build/runtime | `debian:trixie-slim@sha256:a72b4433de1cf7d6bae0c4cee74d0547f58601a643b3375f070c51600d63b6b2` |
| Debian packages | Debian and Debian Security snapshots `20261120T000000Z`, trixie |
| Shairport Sync | 5.6.3, commit `7ce90d89529dd760488f20592a7cbff626672f6c` |
| FFmpeg and libav* | Debian `7:7.1.5-0+deb13u1` |
| Reference FLAC CLI / libFLAC | Debian `1.5.0+ds-2`, CLI 1.5.0 |
| Avahi daemon | Debian `0.8-16` |
| Avahi utilities (coexistence builds) | Debian `avahi-utils=0.8-16`, same snapshot |
| D-Bus | Debian `1.16.2-2` |
| Tini | Debian `0.19.0-3+b8` |
| libsoxr | Debian `0.1.3-4+b2` |
| YAML | `gopkg.in/yaml.v3 v3.0.1`, checksums in go.sum |
| NQPTP | Not included; AirPlay 2 is rejected explicitly |

The mDNS coexistence fix adds `avahi-utils=0.8-16` from the same dated Debian
archive for discovery diagnostics and isolated multicast tests. It adds no
long-running process. The pinned Shairport's `mdns/mdns_avahi.c` already registers
the configured address under a per-port hostname with `AVAHI_PUBLISH_NO_REVERSE`.
Coexistence disables Avahi's automatic address publication to avoid competing
reverse records for one IP, while Shairport retains its forward service address.
This was verified directly in the pinned receiver build source and by resolving
the advertised service from a separate Avahi daemon. No dependency versions changed.

CI/release pins verified from upstream tag refs and the container registry on
2026-11-28:

| Tool | Pin |
| --- | --- |
| actions/checkout v4.2.2 | `11bd71901bbe5b1630ceea73d27597364c9af683` |
| docker/setup-buildx-action v3.11.1 | `e468171a9de216ec08956ac3ada2f0791b6bd435` |
| docker/login-action v3.5.0 | `184bdaa0721073962dff0199f1fb9940f07167d1` |
| actions/github-script v7.0.1 | `60a0d83039c74a4aee543508d2ffcb1c3799cdea` |
| actions/setup-node v4.4.0 | `49933ea5288caeca8642d1e84afbd3f7d6820020` |
| Node.js for release helper tests | `22.14.0` |
| Buildx | `v0.26.1`, upstream tag commit `1a8287f22cf5a38339a4c1bf432b803c5f8b2aae` |
| BuildKit | `moby/buildkit:v0.23.2@sha256:ddd1ca44b21eda906e81ab14a3d467fa6c39cd73b9a39df1196210edcb8db59e` |
| Local workflow validator | actionlint `v1.7.7`, upstream commit `03d0035246f3e81f36aed592ffb4bebf33a03106` |

GitHub-hosted OS images use `ubuntu-24.04` and `ubuntu-24.04-arm`; GitHub maintains
their Docker Engine and Compose versions. Buildx/BuildKit, Go, Actions code and
container dependencies are explicitly pinned. Runner updates can still affect CI.

All transitive apt dependencies resolve from the dated archive, not a moving
distribution mirror. Package signature verification remains enabled; historical
Release expiry is disabled for this immutable snapshot. Update the snapshot and
explicit codec pins together, then rebuild and requalify. This is reproducible
dependency selection, not a claim that two builds have byte-identical artifacts.

The web manager adds no runtime or JavaScript package dependencies. Its HTML,
CSS and JavaScript are embedded in the Go binary and load without a CDN, Node.js
or an external service. Each endpoint uses the same pinned receiver and codec
executables. The `web-test` Docker stage adds only the repository's Go integration
helper; the final runtime image excludes that helper.

The image entrypoint uses pinned Tini to reap orphaned descendants if an endpoint
process crashes. Tini forwards termination to the manager, which owns the ordered
endpoint and discovery shutdown. It does not broadcast signals across their
process groups. The pin was verified in the dated Debian archive for amd64 and
is also listed for arm64 in [Debian's package metadata](https://packages.debian.org/trixie/tini).

Shairport configure options, verified in the pinned configure.ac:

```text
--with-ssl=openssl --with-avahi --with-soxr --with-ffmpeg
--without-airplay-2 --sysconfdir=/etc
```

The integration patch adds `audio_bridge.c` unconditionally; it does not
invent an upstream configure flag. It also logs fixed RTSP lifecycle messages
without request contents and skips the local-device priming-silence burst for
the bridge backend. Source silence and missing-packet handling are preserved.
`adapter/apply.sh` checks the exact Git SHA and
runs `git apply --check` before applying. The original pipe backend remains in
upstream source but is not selected or compiled. Inspection confirmed its lack of
flush and delay callbacks. Shairport 5.6.3 uses get_configuration/configure instead
of the older start callback. The adapter supplies prepare, configure, play, flush,
stop, volume, mute and availability, and leaves physical timing callbacks absent.

The bridge's `receiver.latency_offset_seconds` maps to the existing pinned
`general.audio_backend_latency_offset_in_seconds`, not a new upstream field.
The [sample configuration documents this fixed output offset](https://github.com/mikebrady/shairport-sync/blob/7ce90d89529dd760488f20592a7cbff626672f6c/scripts/shairport-sync.conf#L89-L94).
Inspection of [classic RTP synchronization](https://github.com/mikebrady/shairport-sync/blob/7ce90d89529dd760488f20592a7cbff626672f6c/rtp.c#L445-L475)
confirmed that the offset shifts the synchronization anchor and resulting player
release schedule. We accept -1.5 through 0.0 seconds and retain the 0.0 default.
The private Windows -1.0 experiment reduces retransmission time and requires
hardware requalification. It does not implement physical downstream timing.
The patch also logs timestamped RTSP RECORD without request contents; RECORD is
not assumed to accompany every resume.

Classic identity in this revision hashes the logical name and hardware-address
bytes. There is no classic `general.hardware_address` config field. The adapter's
documented `bridge.identity` takes a persistent twelve-digit hexadecimal identity
and replaces those bytes before upstream computes its advertisement prefix. This
does not depend on target discovery or the container's mutable virtual MAC.

Avahi is the sole mDNS implementation. TinySVCmDNS and the old built-in ALAC
decoder are deprecated for security reasons in the pinned upstream configure
and sample configuration; neither is used. FFmpeg decodes received ALAC and a
separately supervised process encodes the live FLAC output. Validated
`audio.flac_encoding` selects `compressed` (default, FFmpeg) or `verbatim`
(reference FLAC), with identical process/buffer lifecycle and FLAC HTTP semantics.
The second encoding mode follows the owner's failed latency/lyrics-alignment
result and keeps PCM unchanged. Status reports `flac_encoding`. The failed WAV
evaluation is recorded in [HARDWARE-TESTS.md](HARDWARE-TESTS.md); it is not shipped
as a production codec option.

FLAC encoding now explicitly passes `-metadata_header_padding` from validated
`audio.flac_header_padding_bytes` (0..65536, default 8192). The
[FFmpeg 7.1.5 FLAC muxer](https://github.com/FFmpeg/FFmpeg/blob/n7.1.5/libavformat/flacenc.c#L156-L186)
implements this as a real PADDING metadata block. The 65536-byte private Windows
profile addresses a reproduced renderer control stall without changing samples,
compression, live-stream length semantics or dependency pins. Pinned-binary tests
check padding contents, unknown total sample count, sample-exact decode and bounded
HTTP retention; see the dedicated command in [HARDWARE-TESTS.md](HARDWARE-TESTS.md).

Reference FLAC comes from the same Debian snapshot as the existing runtime,
pinned to `flac=1.5.0+ds-2`; `runtime.flac` defaults to the `flac` executable.
The pinned CLI accepts the exact verbatim command arguments:

```text
--silent --force-raw-format --endian=little --sign=signed --channels=2
--bps=16 --sample-rate=44100 --no-seektable --padding=<configured bytes>
--no-mid-side --blocksize=1152 --max-lpc-order=0
--disable-constant-subframes --disable-fixed-subframes --stdout -
```

These disable predictive and constant subframes while retaining ordinary lossless
FLAC framing. Lossless elimination of unused low bits remains possible; near-PCM
byte rates are expected for the evaluated material, not a universal fixed rate.
The two subframe-disable switches are upstream testing options present in the
[pinned 1.5.0 CLI](https://github.com/xiph/flac/blob/1.5.0/src/flac/main.c#L207),
so dependency updates must rerun the actual encoder/subframe tests. LPC/order,
raw-format and block options are described in the [official CLI reference](https://xiph.org/flac/documentation_tools_flac.html).
The pinned [encoder's low-bit removal](https://github.com/xiph/flac/blob/1.5.0/src/libFLAC/stream_encoder.c#L3592)
is preserved rather than adding noise or changing samples to force bitrate.
The encoder is canceled/reaped by the same Go supervisor. Debian's packaged
copyright/source information remains in the image; this mode adds no private fork.

Runtime privilege evidence: the packaged Avahi daemon always verifies that
`/run/avahi-daemon` belongs to its avahi user and group, even with
`--no-drop-root`. A fresh root-owned directory with all capabilities dropped
fails that check. Adding CHOWN alone also fails to write its PID file. Instead,
the image creates that directory as avahi:avahi with mode 0770, and Compose adds
the avahi supplementary group while dropping every capability. Only
`/run/bridge` is mounted as tmpfs, preserving the prepared Avahi directory in the
container's ephemeral writable layer. The daemon remains foreground, with no
chroot and no host D-Bus mount. This zero-capability setup passed two isolated
container smoke runs, including receiver death and complete child reaping. It
does not establish physical LAN discovery or native Linux host qualification.
The upstream behavior is visible in
[Avahi runtime directory initialization](https://github.com/avahi/avahi/blob/v0.8/avahi-daemon/main.c#L1311).

Reproduce the isolated supervisor test, including identity persistence across
container recreation. The network is internal so the test receiver is not
advertised on the user's physical LAN:

```sh
docker network create --internal bridge-supervisor-test
docker volume create bridge-supervisor-test-state
for pass in 1 2; do
  docker run --rm --network bridge-supervisor-test --cap-drop ALL \
    --group-add avahi --security-opt no-new-privileges:true \
    --tmpfs /run/bridge --tmpfs /tmp \
    -e SMOKE_STATE_DIR=/var/lib/bridge \
    -v bridge-supervisor-test-state:/var/lib/bridge \
    -v "$PWD/deploy/smoke.sh:/smoke.sh:ro" \
    --entrypoint sh shairport-sync-sonos:local /smoke.sh
done
docker volume rm bridge-supervisor-test-state
docker network rm bridge-supervisor-test
```

The image retains Debian component copyright/license files under
`/usr/share/doc`, plus Shairport's upstream LICENSES under
`/usr/share/doc/bridge/licenses`. Shairport includes permissive licenses for its
components; Debian FFmpeg includes GPL-enabled components. The reference FLAC
CLI is GPL-2.0-or-later and libFLAC carries its upstream BSD-style license;
their Debian copyright files are retained. Redistributors must
honor the corresponding source and license obligations. Build scripts, exact
source revision, Debian source package versions and the local patch are retained
to make the matching sources identifiable. No personal fork is required.

Primary references:

- [Pinned Shairport API](https://github.com/mikebrady/shairport-sync/blob/7ce90d89529dd760488f20592a7cbff626672f6c/audio.h)
- [Pinned pipe implementation](https://github.com/mikebrady/shairport-sync/blob/7ce90d89529dd760488f20592a7cbff626672f6c/audio_pipe.c)
- [Pinned configuration/build requirements](https://github.com/mikebrady/shairport-sync/blob/7ce90d89529dd760488f20592a7cbff626672f6c/configure.ac)
- [Go published downloads](https://go.dev/dl/?mode=json)
- [Debian package archive](https://snapshot.debian.org/)
- [Docker host networking](https://docs.docker.com/engine/network/drivers/host/)
- [Docker restart behavior](https://docs.docker.com/engine/containers/start-containers-automatically/)

Recheck pins without selecting new versions implicitly:

```sh
git ls-remote --tags https://github.com/mikebrady/shairport-sync.git refs/tags/5.6.3
docker buildx imagetools inspect golang:1.27.4-trixie
docker buildx imagetools inspect debian:trixie-slim
docker build --target receiver-build -t bridge-receiver-check .
docker run --rm bridge-receiver-check /out/shairport-sync -V
```

## Windows launcher

The Windows helper is cross-compiled for amd64 using the same pinned Go image.
No npm modules are used. Host tooling exercised: Windows PowerShell 5.1, Node.js
24.18.0, WSL 2.5.10 (kernel 6.6.87.2), and Docker Engine 29.9.3 via Docker Desktop.
These host tools are prerequisites, not downloaded or upgraded by the launcher.
VS Code uses its built-in JavaScript debugger. Linux dependencies and receiver
build options remain identical to the pinned image above. Windows ARM64 is untested.
