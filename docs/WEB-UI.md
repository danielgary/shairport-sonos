# Web setup and multiple AirPlay destinations

The web manager configures up to 16 Sonos rooms. Each enabled room has its own
stable AirPlay identity, Shairport process, bounded audio session and opaque HTTP
streams. One Go manager supervises the sessions and a shared private Avahi/D-Bus
pair. Existing groups are refused; the manager never creates or changes a group.
Pinned Tini is the image's init process and reaps orphaned receiver descendants
after an endpoint crash. The Go manager retains ordered shutdown and bounded
endpoint restarts; a failed endpoint does not restart other selected rooms.

## Docker host compatibility

This is a Linux container image. The same application can run on different Docker
hosts, but AirPlay discovery and Sonos HTTP fetching require a reachable LAN
interface and multicast path. Starting the UI alone does not establish that path.

| Host | Deployment path | Qualification |
| --- | --- | --- |
| Native Linux Docker Engine | `compose.web.yaml`, host networking, actual LAN interface | Intended deployment; qualify the selected source and rooms |
| Linux NAS with Docker/Compose and host-network support | Same Compose file, with NAS-specific LAN and port checks | Device-specific; not every NAS exposes these capabilities |
| Windows or macOS Docker Desktop | Linux containers; host networking is opt-in in Desktop 4.34+ | UI can run; LAN discovery/reception and speaker reachability remain unqualified |
| Windows/macOS host with a Linux VM bridged onto the LAN | Docker Engine inside that VM, using the VM's reachable LAN interface | Recommended route when Desktop cannot provide the required LAN path; validate VM networking |
| Windows mirrored-WSL web launcher | **Windows: Sonos web UI (LAN)** in VS Code, with native Windows discovery hints | Uses the existing Linux runtime and LAN interface; multi-room playback needs qualification |
| Windows mirrored-WSL single-room launcher | **Windows: AirPlay to Sonos** in VS Code | Owner's single-room playback report applies here; separate from web multi-room qualification |

Docker Desktop's host-network implementation works at layer 4 and does not give
containers direct access to the host's interfaces or IP bindings. Enable it under
Settings > Resources > Network when evaluating it. This differs from native Linux
host networking. [Docker host-network documentation](https://docs.docker.com/engine/network/drivers/host/).

Check the loaded image architecture with the command below. Build support,
emulated tests and real playback are separate evidence levels; the current
[status](STATUS.md) records completed architecture checks. Do not assume an amd64
archive is a native ARM64 image.

```sh
docker image inspect shairport-sync-sonos:local --format '{{.Os}}/{{.Architecture}}'
```

## Start on Windows

Choose **Windows: Sonos web UI (LAN)** in VS Code Run and Debug and press **F5**.
It requires Windows 11, mirrored WSL 2, Docker Desktop with Linux containers and
Node.js 22 or newer. The launcher builds the pinned Docker image, then runs its
web manager in the dedicated WSL runtime at <http://127.0.0.1:18080>. Select your
LAN interface/address, discover rooms and apply the destinations you want.
The UI has no login.

The VS Code launcher uses native Windows SSDP for read-only discovery hints once
per minute when Linux multicast misses replies. The manager verifies those hints and filters out bonded
satellites and invisible rooms. On the tested host, Windows found seven devices
while Docker/WSL multicast returned none. Finding devices is separate from
verifying AirPlay reception and speaker HTTP access.

State persists in `.windows/web-state`. If there is no saved Windows web
configuration, the first launch imports existing Docker preview state and retains
receiver identities. Correct any imported container-only address by selecting the
LAN interface in the UI and applying. Stop debugging to stop the runtime;
the existing single-room launcher and Windows web launcher cannot run together
for this workspace. See [Windows commands and networking](WINDOWS.md#web-setup-on-the-lan).

The **Docker: Sonos web UI (Desktop preview)** launch is a separate UI preview at
<http://127.0.0.1:18080>. Its published UI port does not solve LAN multicast.
The Windows LAN launcher stops that preview's Compose project to free the UI port.
After the initial import, its Compose volume and `.windows/web-state` are separate;
later changes are not synchronized.

For command-line launch, run `.\scripts\windows.ps1 -Action Web` in PowerShell.
This refreshes discovery at startup only; run `-Action RefreshWebDiscovery` to
refresh again. Read endpoint status with
`Invoke-RestMethod http://127.0.0.1:18080/api/status` and stop with
`.\scripts\windows.ps1 -Action Stop`. Existing Windows `Status`/`Doctor` actions
remain specific to the single-room YAML configuration.

## Start on native Linux

Use Docker Engine and Compose on the source/speaker LAN, with a reachable IPv4
interface and no conflicting responder on UDP 5353. Stop any single-room instance
before enabling its replacement to avoid duplicate identities and port conflicts.

Hosts already running Homebridge or another mDNS responder can evaluate the
explicit [mDNS coexistence option](TROUBLESHOOTING.md#shared-host-mdns-conflicts)
in builds containing that fix. It is not available in the original v0.1.1 image.

```sh
docker compose -f compose.web.yaml build
docker compose -f compose.web.yaml up -d
docker compose -f compose.web.yaml logs --tail=100 bridge
```

Open <http://127.0.0.1:8080> on the Docker host. Select the LAN interface, discover
Sonos rooms, select the rooms to expose, and save. Start music by selecting the
corresponding destination in the source's AirPlay picker. Saving configuration
does not itself start music on a speaker.

For a remote Linux host, keep the default loopback listener and use an SSH tunnel:

```sh
ssh -L 8080:127.0.0.1:8080 user@docker-host
```

Then open <http://127.0.0.1:8080> locally. To expose the UI on the trusted LAN,
set `BRIDGE_UI_LISTEN=0.0.0.0:8080` when starting Compose. The UI opens directly
without a login. Loopback remains the default listener.

```sh
BRIDGE_UI_LISTEN=0.0.0.0:8080 docker compose -f compose.web.yaml up -d
```

## State and operation

The `bridge-web-state` volume stores room selection and stable receiver identities
under `/var/lib/bridge`. Preserve it across recreation. Endpoint audio and IPC
sockets are temporary. This classic receiver has no invented pairing database.

```sh
docker compose -f compose.web.yaml stop
docker compose -f compose.web.yaml up -d
docker compose -f compose.web.yaml down
```

`docker compose -f compose.web.yaml exec bridge bridge web-status` checks manager
liveness. The unauthenticated `/healthz` endpoint is healthy during initial setup;
`/readyz` separately reports configured receiver infrastructure readiness. Speaker
availability is separate, and an offline room does not make the manager unhealthy.
Docker health alone does not restart a process; the supervisor owns child failure
handling and `restart: unless-stopped` handles container exits.

Do not use `down -v` to recreate the container if identities should survive.
Disabling a room stops its receiver and cancels its active session using the same
ownership checks as single-room mode. A user-selected Sonos source is never
automatically restored or overwritten during cleanup or recovery.

The web profile starts with classic AirPlay, stereo 16-bit/44.1 kHz FLAC,
verbatim encoding, 65536 bytes of FLAC header padding, a 0.5-second PCM startup
target and a -1.0-second receiver timing offset. These are the profile used in the
owner's single-room validation, not a universal acoustic-latency guarantee.
AirPlay 2 and NQPTP are not included. Each destination accepts one source session;
different destinations are independent, without synchronized multi-speaker output.

## Ports and host networking

| Purpose | Address/ports |
| --- | --- |
| Setup UI | Loopback TCP 8080 by default |
| mDNS advertisement | Selected interface, UDP 5353 |
| Sonos discovery/control | SSDP UDP 1900; device-description-derived HTTP services |
| AirPlay RTSP | Selected interface, TCP 5000 through 5015 |
| AirPlay audio/control/timing | UDP 6001 through 6160, allocated per endpoint |
| Speaker audio fetch | Selected LAN address, TCP 8090 through 8105 |
| Per-endpoint management | Loopback TCP 10090 through 10105 |

The endpoint ranges reserve capacity for up to 16 rooms; enabled endpoints use
their assigned slots. There are no Compose `ports:` mappings with host networking.
Do not add privileged mode, host D-Bus mounts, host IPC, or sound devices.

An ordinary Docker bridge network with port 8080 published can expose the UI,
but publishing that port alone does not make AirPlay multicast, incoming audio
or Sonos fetches work. The following starts a UI-only evaluation with persistent
state:

```sh
docker run -d --name sonos-web-preview --restart unless-stopped \
  --cap-drop ALL --group-add avahi --security-opt no-new-privileges:true \
  -p 127.0.0.1:8080:8080 -e BRIDGE_UI_LISTEN=0.0.0.0:8080 \
  -v sonos-web-preview-state:/var/lib/bridge shairport-sync-sonos:local
```

Open <http://127.0.0.1:8080>. Stop this preview with
`docker stop sonos-web-preview` before using the same UI port for Compose.
Actual playback requires administrator-provided LAN routing and multicast access.
On suitable Linux networks, an externally configured macvlan network is another
option; it requires appropriate physical-network support and normally isolates
the container from its host. It is not a Docker Desktop workaround provided by
this project. The bridge does not change host routing, firewall or network
drivers automatically. [Docker macvlan documentation](https://docs.docker.com/engine/network/drivers/macvlan/).

Do not select a container-only address merely because it appears in the UI.

## Move the image to another host

No public registry name or published release is assumed. Build locally, or use
an exported archive whose architecture matches the destination. To export a
completed local build:

```sh
mkdir -p artifacts
docker save --output artifacts/shairport-sync-sonos-web.tar shairport-sync-sonos:local
```

The locally prepared standalone package in `artifacts/` contains separate
`shairport-sync-sonos-web-amd64.tar` and `shairport-sync-sonos-web-arm64.tar`
archives, `SHA256SUMS`, `INSTALL.txt`, and a `compose.web.yaml` without a build
directive. Copy the matching archive and that Compose file to the destination,
load the archive, then run `docker compose -f compose.web.yaml up -d`.
Both architectures passed isolated receiver lifecycle tests; ARM64 ran under
emulation. These local artifacts are ignored by Git and are not registry releases.

To reproduce both architectures with a multi-platform-capable Buildx builder and
image store:

```sh
docker buildx build --platform linux/amd64,linux/arm64 --load -t shairport-sync-sonos:local .
docker save --platform linux/amd64 -o artifacts/shairport-sync-sonos-web-amd64.tar shairport-sync-sonos:local
docker save --platform linux/arm64 -o artifacts/shairport-sync-sonos-web-arm64.tar shairport-sync-sonos:local
```

Copy that archive and `compose.web.yaml` to the other host, then load and start:

```sh
docker load --input artifacts/shairport-sync-sonos-web.tar
docker compose -f compose.web.yaml up -d --no-build
```

The archive contains the image, not your selected rooms or receiver
identities. Configure the new host in the UI or separately migrate its state
volume while stopped. Do not run two copies of the same receiver identities
on the LAN at once. Hardware validation still applies on the new host.

## Validation

Exercise two real receivers, independent disable, restart persistence and listener
cleanup without a physical speaker. Keep the test on Docker's isolated default
network, with synthetic targets only:

```sh
docker build --target web-test -t shairport-sync-sonos:web-test .
docker run --rm --cap-drop ALL --group-add avahi \
  --security-opt no-new-privileges:true --tmpfs /run/bridge --tmpfs /tmp \
  shairport-sync-sonos:web-test
```

After building the runtime image, exercise initial setup and shutdown in an
isolated Docker network. This does not discover or control a LAN speaker:

```sh
docker network create --internal bridge-web-test
docker run --rm --network bridge-web-test --cap-drop ALL --group-add avahi \
  --security-opt no-new-privileges:true --tmpfs /run/bridge --tmpfs /tmp \
  -v "$PWD/deploy/web-smoke.sh:/web-smoke.sh:ro" --entrypoint sh \
  shairport-sync-sonos:local /web-smoke.sh
docker network rm bridge-web-test
```

Verify that every selected room appears as a separate AirPlay destination, plays
through the intended room, and retains its identity after container recreation.
Test independent simultaneous sources, pause/resume, manual Sonos takeover,
disabled-room cleanup, and existing-group refusal. Record source, speaker models,
firmware, host, delays and failures in [HARDWARE-TESTS.md](HARDWARE-TESTS.md).
The owner's 2026-11-24 successful report covers the earlier single-room runtime;
it does not qualify multiple simultaneous endpoints, a 30-minute run or endurance.

For YAML/CLI deployment, continue to use the existing `compose.yaml` and
`config.yaml`. That Compose file explicitly selects `bridge run`, while the image
default starts the web manager. The Windows single-room F5 option invokes `run`;
the Windows LAN web option invokes `web` in the same dedicated Linux runtime.
