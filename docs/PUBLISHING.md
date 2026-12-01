# Publishing shairport-sonos

The release workflow publishes `ghcr.io/<lowercase-owner>/shairport-sonos` for
Linux AMD64 and ARM64. The image name stays `shairport-sonos` even if the GitHub
repository has a different name. Publishing runs on version tags such as
`v1.0.0` or `v1.0.0-rc.1`; it does not publish a floating `latest` tag.

## One-time repository setup

Push the repository to GitHub and enable GitHub Actions. The workflows use the
automatic `GITHUB_TOKEN`; no personal access token or registry password secret
is needed. Organization policy must permit Actions to publish packages and
create releases. Publishing jobs request `packages: write` and the release job
requests `contents: write`; ordinary verification has read-only permissions.

Project code uses the [MIT license](../LICENSE). Preserve the dependency notices and provide matching third-party
sources as required by the redistributed components. See
[dependency and redistribution notes](DEPENDENCIES.md). GitHub's automatic
repository source archive does not include all upstream or Debian sources.

After the first successful image push, open the `shairport-sonos` package under
your GitHub account or organization, select **Package settings**, then
**Change visibility > Public**. A public repository does not automatically make
the container public. This is a one-time package setting; the workflow does not
change it through an undocumented API. Public GHCR images allow anonymous pulls.
See [GitHub package visibility documentation](https://docs.github.com/en/packages/learn-github-packages/configuring-a-packages-access-control-and-visibility).

## Create a release

Commit the intended release changes and push the branch, then create and push
the version tag. Replace the example version and branch as appropriate:

```sh
git push origin main
git tag -a v1.0.0 -m "Release v1.0.0"
git push origin v1.0.0
```

Branch pushes and pull requests run the reusable verification workflow. A tag
release runs those same checks on native AMD64 and ARM64 runners before
publishing. Checks include the Go race tests, receiver harness, codec/simulator
tests and container smoke tests. They do not prove audible hardware playback.

The publishing matrix builds each architecture, pushes staging tags unique to
the workflow run, and combines the successful builds into the versioned image.
The GitHub release contains:

- `compose.yaml`, with the multi-architecture image pinned by digest and no
  local build requirement.
- `INSTALL.txt`, with installation commands and networking requirements.
- `SHA256SUMS`, for checking the downloaded installation files.

Prerelease tags create prereleases. Inspect the Actions run and release assets
before sharing the release. The generated Compose file selects the correct
image architecture automatically. Keep published version tags unchanged and
use a new version for subsequent changes.

## Install a published release

On a native Linux Docker Engine host on the same LAN as the source and speakers,
download the release assets into a persistent directory. Replace `OWNER`, `REPO`
and the example version with your actual GitHub release location:

```sh
mkdir -p shairport-sonos
cd shairport-sonos
release=https://github.com/OWNER/REPO/releases/download/v1.0.0
curl -fL "$release/compose.yaml" -o compose.yaml
curl -fL "$release/INSTALL.txt" -o INSTALL.txt
curl -fL "$release/SHA256SUMS" -o SHA256SUMS
sha256sum -c SHA256SUMS
docker compose pull
docker compose up -d
docker compose logs --tail=100 bridge
```

Open <http://127.0.0.1:8080> on the Docker host, select its LAN interface and
choose the Sonos rooms. The UI has no access-token login. For a remote host,
forward its loopback UI over SSH from your workstation:

```sh
ssh -N -L 8080:127.0.0.1:8080 USER@DOCKER_HOST
```

Alternatively, explicitly set `BRIDGE_UI_LISTEN` to a reachable address when
starting Compose, for example `BRIDGE_UI_LISTEN=192.168.1.10:8080 docker compose
up -d`. That makes the unauthenticated UI reachable at the selected address.
Host networking provides the LAN audio path; do not add misleading `ports`
mappings to this service. Stop with `docker compose down`; keep the named volume
to preserve room selection and receiver identities.

Docker Desktop networking is different. Publishing this image does not fix
Desktop multicast or speaker reachability. Windows users should retain the
documented [Windows LAN launcher](WINDOWS.md#web-setup-on-the-lan); it builds and
runs the Linux runtime in mirrored WSL. See the
[host compatibility matrix](WEB-UI.md#docker-host-compatibility).

## Validation status

On 2026-12-01, [v0.1.2](https://github.com/danielgary/shairport-sonos/releases/tag/v0.1.2)
passed the existing native AMD64/ARM64 pipeline including the new shared-host
mDNS regression, then published images and digest-pinned installation assets.
Public asset checksums and anonymous registry manifest access were verified;
the Compose digest matched the manifest containing exactly AMD64 and ARM64.
Shared hosts must explicitly set `BRIDGE_MDNS_ALLOW_OTHER_STACKS=true` in `.env`.
Owner-host installation and AirPlay hardware verification remain pending.

On 2026-11-28, the workflow published
[v0.1.1](https://github.com/danielgary/shairport-sonos/releases/tag/v0.1.1) to
the public repository and GHCR after native AMD64 and ARM64 verification and
image smoke tests. Downloaded release assets passed checksum and Compose
validation, including equality with the live registry manifest digest. The owner
set the package to Public and anonymous AMD64 and ARM64 pulls succeeded. The
pulled AMD64 image passed its web startup/restart/shutdown smoke test. This is
packaging evidence, not audible hardware qualification.

The earlier v0.1.0 attempt pushed its images but failed during digest extraction,
before creating a GitHub release. The correction hashes the exact bytes from
`buildx imagetools inspect --raw`; the pinned Buildx version's `.Manifest` format
shortcut prints a human-readable table. The correction was checked against an
actual registry digest before v0.1.1 completed. See [STATUS.md](STATUS.md) and
[HARDWARE-TESTS.md](HARDWARE-TESTS.md) for the separate implementation and hardware
evidence.
