# shairport-sonos

A self-hosted bridge that receives classic AirPlay with a patched Shairport Sync
and plays lossless FLAC through Sonos. The web manager discovers rooms and exposes
up to 16 independent AirPlay destinations in one Docker Compose service. The
original YAML/CLI mode still supports one configured room. It does not use AirConnect.

Windows users can launch the same Linux receiver from VS Code using the dedicated
WSL runtime described below.

Project code is [MIT licensed](LICENSE). Bundled upstream components retain
their own licenses; see [dependency notices](docs/DEPENDENCIES.md).

The owner reported the single-room iPhone/Apple Music setup "works perfectly" on
2026-11-24. Multi-room playback, measured acoustic timing, 30-minute acceptance
and four-hour endurance remain unverified.
See [current evidence](docs/STATUS.md) and [hardware tests](docs/HARDWARE-TESTS.md).

## Quick start with web setup

The examples below use the versioned AMD64/ARM64 image
`ghcr.io/danielgary/shairport-sonos:v0.1.1`. For a digest-pinned installation,
download `compose.yaml`, `INSTALL.txt` and `SHA256SUMS` from the corresponding
[GitHub release](https://github.com/danielgary/shairport-sonos/releases).
See [publishing and installation](docs/PUBLISHING.md) for release tags and the
one-time GHCR public visibility setting.

### Linux host: full LAN receiver

Use native Linux Docker Engine with Compose on the same LAN as your AirPlay
source and Sonos speakers. Save this as `compose.yaml` in a dedicated directory:

```yaml
name: shairport-sonos
services:
  bridge:
    image: ghcr.io/danielgary/shairport-sonos:v0.1.1
    command: [web, --state-dir, /var/lib/bridge, --listen, "${BRIDGE_UI_LISTEN:-127.0.0.1:8080}"]
    environment:
      BRIDGE_UI_LISTEN: "${BRIDGE_UI_LISTEN:-127.0.0.1:8080}"
    network_mode: host
    restart: unless-stopped
    stop_grace_period: 60s
    cap_drop: [ALL]
    group_add: [avahi]
    security_opt: [no-new-privileges:true]
    volumes:
      - bridge-web-state:/var/lib/bridge
    tmpfs:
      - /run/bridge:mode=0755
      - /tmp:mode=1777
    healthcheck:
      test: [CMD, /usr/local/bin/bridge, web-status]
      interval: 15s
      timeout: 5s
      start_period: 10s
      retries: 3
volumes:
  bridge-web-state:
```

Run beside that file:

```sh
docker compose pull
docker compose up -d
docker compose logs --tail=100 bridge
```

Open <http://127.0.0.1:8080> on the Docker host, select its LAN interface, discover
rooms, select destinations and save. For a remote Docker host, run
`ssh -N -L 8080:127.0.0.1:8080 USER@DOCKER_HOST` on your workstation, then open
the same URL there. Select a room's destination in your source's AirPlay picker.
Host networking supplies the LAN interface; this example needs no `ports` mapping.
See [web setup](docs/WEB-UI.md) for port conflicts and source/speaker validation.

### Windows Docker Desktop: web UI preview

Docker Desktop must run Linux containers. Save this as `compose.yaml` in a
separate directory. It forwards the web UI to Windows localhost port 18080:

```yaml
name: shairport-sonos
services:
  bridge:
    image: ghcr.io/danielgary/shairport-sonos:v0.1.1
    command: [web, --state-dir, /var/lib/bridge, --listen, "0.0.0.0:8080"]
    environment:
      BRIDGE_UI_LISTEN: "0.0.0.0:8080"
    ports:
      - "127.0.0.1:18080:8080"
    restart: unless-stopped
    stop_grace_period: 60s
    cap_drop: [ALL]
    group_add: [avahi]
    security_opt: [no-new-privileges:true]
    volumes:
      - bridge-web-state:/var/lib/bridge
    tmpfs:
      - /run/bridge:mode=0755
      - /tmp:mode=1777
    healthcheck:
      test: [CMD, /usr/local/bin/bridge, web-status]
      interval: 15s
      timeout: 5s
      start_period: 10s
      retries: 3
volumes:
  bridge-web-state:
```

Run in PowerShell beside the file:

```powershell
docker compose pull
docker compose up -d
docker compose logs --tail=100 bridge
```

Open <http://127.0.0.1:18080>. The UI has no login. On the tested Windows host,
the Docker Desktop preview loaded the UI but did not discover Sonos rooms.
This port mapping does not provide LAN multicast or AirPlay reception. For the
Windows LAN audio path, use the mirrored-WSL launcher below.

For either Compose example, stop with `docker compose down`. Preserve the named
state volume to keep room selections and receiver identities; do not add `-v`.

### Windows LAN receiver with VS Code

On Windows, choose **Windows: Sonos web UI (LAN)** in VS Code Run and Debug and
press **F5**. Use Windows 11, mirrored WSL 2, Docker Desktop running Linux
containers, and Node.js 22 or newer. This builds the pinned image and runs its
Linux web manager in the dedicated WSL runtime at <http://127.0.0.1:18080>.
Native Windows discovery supplies speaker hints when WSL multicast misses replies.
Select your LAN interface, discover rooms, select destinations and apply. Room selection and receiver
identities persist in `.windows/web-state`. Stop debugging to stop the runtime.
See [Windows web setup](docs/WINDOWS.md#web-setup-on-the-lan) for exact commands.

The **Docker: Sonos web UI (Desktop preview)** VS Code entry also previews the UI.
Its Compose volume is separate from Windows web state. The Windows LAN launcher
stops that workspace-managed preview to free the UI port and imports its saved
room configuration on first use when no Windows web configuration exists.
Stop a separately launched Compose example yourself before using the Windows LAN
launcher, since both use localhost port 18080.

### Build the web receiver from source

On a native Linux Docker Engine host on the same LAN as your source and Sonos:

```sh
docker compose -f compose.web.yaml up -d --build
docker compose -f compose.web.yaml logs --tail=100 bridge
```

Open <http://127.0.0.1:8080>, select the LAN interface, discover rooms, select the
rooms to expose, and save. Choose a room's destination from your AirPlay picker.
Keep the named state volume to preserve receiver identities. No YAML editing is
required for this mode. Use [web setup instructions](docs/WEB-UI.md) for remote
access, ports, shutdown and validation. The Linux image can be
deployed on suitable Linux hosts or NAS systems, or loaded on another Docker host.
See the [host compatibility matrix](docs/WEB-UI.md#docker-host-compatibility):
Windows/macOS Docker Desktop can run the UI, but LAN audio networking needs separate
validation. A Linux VM bridged onto the LAN is the recommended alternative when
Desktop cannot provide that path. Windows users can use the mirrored-WSL web
launcher above or the existing single-room path below.
See [image export/load](docs/WEB-UI.md#move-the-image-to-another-host)
for deployment without a registry.

## Quick start on Windows with VS Code

Use Windows 11, WSL 2 with mirrored networking, Docker Desktop running Linux
containers, and Node.js 22 or newer on PATH. Open this folder in ordinary Windows
VS Code, choose **Windows: AirPlay to Sonos** in Run and Debug, and press **F5**.
No Go extension is required.

The first launch builds the pinned Docker image and imports a dedicated WSL
distribution. In the integrated terminal, choose your Wi-Fi/LAN interface and
Sonos room. Discovery checks both Windows and WSL. Your choices are saved in
ignored `config.windows.yaml`; the receiver identity lives in `.windows/state`.
Select **Sonos AirPlay Bridge** on your AirPlay source. Stop debugging to stop the
bridge and its receiver children.

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Status
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Doctor
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/windows.ps1 -Action Stop
```

See [Windows setup and troubleshooting](docs/WINDOWS.md) for networking, firewall,
command-line launch, and validation. Receiver startup and read-only Sonos discovery
have been tested on Windows, along with real iPhone streaming. Acoustic timing
and endurance remain pending. This launches the service; it does not attach Go breakpoints.

## Quick start on native Linux

Use a native Linux Docker Engine host on the same reachable LAN as the source
and speaker, with Docker Compose, an available IPv4 interface, and no conflicting
mDNS responder on UDP 5353. The container runs private Avahi and D-Bus instances.
For a host already running Homebridge or another responder, builds from v0.1.2
include an explicit [mDNS coexistence option](docs/TROUBLESHOOTING.md#shared-host-mdns-conflicts).
Docker Desktop host networking needs separate validation; this project's Docker
Desktop build tests do not establish LAN multicast compatibility.

```sh
cp config.example.yaml config.yaml
ip -4 address show
docker compose build
docker compose run --rm bridge discover --interface eth0
```

Edit `config.yaml`: set `network.interface` and `network.lan_address` to that
Linux host's interface/address; set `target.uuid` to the discovered `RINCON_...`
UUID. `target.bootstrap_ip` is an optional discovery hint, not the identity.
Keep `receiver.mode: classic`. The service rejects AirPlay 2 explicitly because
this build does not include NQPTP. Choose a stable receiver name before first run.

```sh
docker compose run --rm bridge doctor --config /etc/bridge/config.yaml
docker compose up -d
docker compose logs -f --tail=100 bridge
docker compose exec bridge bridge status --config /etc/bridge/config.yaml
```

Select the configured receiver name on your AirPlay source and play music.
Startup targets half a second of arriving PCM plus encoder/control/player buffering;
this is not a measured audible-latency promise. `doctor` reports real-source and
speaker checks as unverified. An offline target does not remove the receiver.

Tune `audio.startup_seconds` in your configuration if needed. The default is
`0.5`; `pcm_queue_seconds: 4` is a capacity limit, not a four-second startup wait.
Pause uses source flush/stop events to stop the owned Sonos stream. Its response
still depends on the source and speaker, so reducing the startup target alone
does not guarantee immediate pause.

For resume latency, `receiver.latency_offset_seconds` exposes Shairport's
downstream timing compensation, from `-1.5` to `0.0` (default). Negative values
advance delivery to the bridge and reduce the receiver's packet-recovery window.
The iPhone/Apple Music experiment and rollback steps are in
[Windows timing diagnostics](docs/WINDOWS.md). This is separate from the startup
buffer and does not promise synchronized or immediate Sonos output.

For a renderer that stalls on `GetMediaInfo` while opening live FLAC, the isolated
compatibility setting `audio.flac_header_padding_bytes: 65536` supplies enough
header data for a 64 KiB probe even during silence. It adds no audio samples.
The default remains `8192`; the larger value reduced this Beam's media-query
stall in controlled tests. See [audio delivery evidence](docs/AUDIO.md).

`audio.flac_encoding` selects `compressed` (default) or `verbatim`. Both deliver
the same lossless stereo FLAC format. Verbatim uses the pinned reference encoder
to deliver more bytes during highly compressible audio; it typically uses bandwidth
closer to PCM. This is a targeted renderer-buffering evaluation,
with audible/lyrics qualification still pending. WAV was evaluated and failed
on the configured speaker, so it is not a production option. See
[encoding behavior and limits](docs/AUDIO.md).

```sh
docker compose stop
docker compose down
```

The named volume retains `/var/lib/bridge/identity.json` across recreation. Do not
use `down -v` if you want to retain the receiver identity. Configuration, state,
and raw captures are ignored by Git. There is no invented pairing database:
this classic build persists its own name/identity only.

## Playback policy

- Each destination maps one Sonos UUID to one source session and stereo 16-bit
  44.1 kHz FLAC. Web mode supports up to 16 independent destinations.
- Existing multi-room groups are refused by default. Set
  `target.allow_existing_group: true` to address the room's existing group. The
  service never creates a group or ungroups speakers. Bonded pairs count as one room.
- Every reset uses a new opaque URL and encoder. Transport stop/start is serialized
  and checked against the owned URI and observed transport state.
- Another source or an unexplained Sonos pause/stop relinquishes ownership. Start
  a fresh AirPlay playback session to reacquire it; retries do not override takeover.
- The first volume application on a fresh connection is capped at Sonos 60.
  Subsequent changed source volume values map -30..0 dB to 0..100; repeated startup
  values retain the cap across resets. Mute maps to
  Sonos mute. PCM is not attenuated again. Check real-source behavior at low volume.
- FLAC reconnect is possible while the beginning is retained. A late reconnect
  requires a controlled generation reset. Seeking and arbitrary byte ranges are
  not advertised. These behaviors require qualification on your Sonos firmware.

## Development and checks

The Docker test target compiles the actual patched C backend, exercises its
callbacks, runs Go tests with the race detector and real encoders, and streams
synthetic audio through IPC/FLAC/HTTP into a Sonos simulator.

```sh
docker build --target test -t shairport-sync-sonos:test .
docker build -t shairport-sync-sonos:local .
docker compose config --quiet
```

With pinned Go 1.27.4, FFmpeg and reference FLAC installed locally:

```sh
gofmt -w cmd internal
go vet ./...
go test -race ./...
sh scripts/e2e.sh
```

The simulator defaults to loopback and synthetic identifiers. To deliberately
send a low-level test tone through a running, configured bridge:

```sh
docker compose exec bridge bridge synthetic --config /etc/bridge/config.yaml --seconds 10 --confirm-target
```

This command causes playback on the configured target. It refuses to run without
the confirmation flag and a validated configuration.

Read [architecture](docs/ARCHITECTURE.md), [IPC](docs/IPC.md),
[audio delivery](docs/AUDIO.md), [Sonos control](docs/SONOS.md),
[dependency pins](docs/DEPENDENCIES.md), and [troubleshooting](docs/TROUBLESHOOTING.md)
for implementation details and limitations.
