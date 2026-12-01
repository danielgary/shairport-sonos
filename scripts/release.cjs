const fs = require('node:fs');
const path = require('node:path');
const crypto = require('node:crypto');

// Docker tags cannot contain SemVer build metadata (+...). Keep release names
// strict so they are also safe image tags, filenames and GitHub release tags.
function validTag(tag) {
  if (typeof tag !== 'string' || tag.trim() !== tag || tag.length > 100 ||
      !/^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$/.test(tag)) return false;
  const separator = tag.indexOf('-');
  return separator < 0 || tag.slice(separator + 1).split('.').every(part => !/^0\d+$/.test(part));
}

function metadata(env) {
  if (env.GITHUB_REF_TYPE !== 'tag' || !validTag(env.GITHUB_REF_NAME)) {
    throw new Error('Expected a version tag such as v0.1.0 or v0.1.0-rc.1.');
  }
  if (!/^[A-Za-z0-9-]+\/[A-Za-z0-9_.-]+$/.test(env.GITHUB_REPOSITORY || '')) {
    throw new Error('Invalid GitHub repository.');
  }
  if (!/^\d+$/.test(env.GITHUB_RUN_ID || '') || !/^\d+$/.test(env.GITHUB_RUN_ATTEMPT || '')) {
    throw new Error('Missing workflow run identity.');
  }
  return {
    image: `ghcr.io/${env.GITHUB_REPOSITORY.split('/')[0].toLowerCase()}/shairport-sonos`,
    tag: env.GITHUB_REF_NAME,
    staging: `build-${env.GITHUB_RUN_ID}-${env.GITHUB_RUN_ATTEMPT}`,
  };
}

function verifyManifest(manifest) {
  const platforms = (manifest.manifests || []).map(m => `${m.platform?.os}/${m.platform?.architecture}`).sort();
  if (platforms.join(',') !== 'linux/amd64,linux/arm64') {
    throw new Error(`Expected exactly linux/amd64 and linux/arm64, got ${platforms.join(',')}`);
  }
}

function manifestDigest(bytes) {
  verifyManifest(JSON.parse(bytes.toString('utf8')));
  // Buildx v0.26.1 --raw preserves registry bytes without adding a newline.
  // Hash these exact bytes, not a parsed/re-serialized representation. Its
  // .Manifest format shortcut prints a table rather than an isolated digest.
  return `sha256:${crypto.createHash('sha256').update(bytes).digest('hex')}`;
}

function writeAssets(image, digest, version, directory = 'dist') {
  if (!/^ghcr\.io\/[a-z0-9-]+\/shairport-sonos$/.test(image) ||
      !/^sha256:[a-f0-9]{64}$/.test(digest) || !validTag(version)) {
    throw new Error('Invalid release image, digest or version.');
  }
  const reference = `${image}@${digest}`;
  const template = fs.readFileSync(path.join(__dirname, '../compose.release.yaml'), 'utf8');
  const placeholder = '${BRIDGE_IMAGE:?Set BRIDGE_IMAGE to a published shairport-sonos version or digest}';
  if (template.split(placeholder).length !== 2) throw new Error('Compose image placeholder must appear exactly once.');
  fs.mkdirSync(directory, { recursive: true });
  fs.writeFileSync(path.join(directory, 'compose.yaml'), template.replace(placeholder, reference));
  fs.writeFileSync(path.join(directory, 'INSTALL.txt'),
    `shairport-sonos ${version}\nImage: ${reference}\n\n` +
    'On a native Linux Docker Engine host on the same LAN as your Sonos and AirPlay source:\n' +
    '  sha256sum -c SHA256SUMS\n  docker compose pull\n  docker compose up -d\n' +
    'Open http://127.0.0.1:8080, choose the LAN interface and rooms, then save.\n' +
    'For a remote host: ssh -L 8080:127.0.0.1:8080 user@docker-host\n' +
    'Logs: docker compose logs --tail=100 bridge\nStop: docker compose down\n' +
    'Keep the named state volume; do not use down -v if you want to keep receiver identities.\n' +
    'Shared mDNS hosts: set BRIDGE_MDNS_ALLOW_OTHER_STACKS=true in .env before starting; see docs/TROUBLESHOOTING.md for coexistence limits.\n' +
    'Docker Desktop needs a separately validated LAN networking path. See the repository Windows instructions.\n' +
    'The web UI has no login. BRIDGE_UI_LISTEN can change its default loopback listener.\n');
  const files = ['compose.yaml', 'INSTALL.txt'];
  const checksums = files.map(name => `${crypto.createHash('sha256').update(fs.readFileSync(path.join(directory, name))).digest('hex')}  ${name}\n`).join('');
  fs.writeFileSync(path.join(directory, 'SHA256SUMS'), checksums);
  return [...files, 'SHA256SUMS'];
}

async function publishRelease({ github, context, core }, env = process.env) {
  const m = metadata(env);
  const body = `Container: \`${m.image}:${m.tag}\`\n\n` +
    `Immutable image: \`${m.image}@${env.IMAGE_DIGEST}\`\n\n` +
    'Download compose.yaml, INSTALL.txt and SHA256SUMS below. Run `docker compose up -d` on a native Linux Docker host. ' +
    'The web setup is at http://127.0.0.1:8080. AMD64 and ARM64 images passed automated checks; see docs/HARDWARE-TESTS.md for hardware qualification.\n\n' +
    'For hosts already running Homebridge or another mDNS responder, set `BRIDGE_MDNS_ALLOW_OTHER_STACKS=true` in `.env`. See [coexistence setup and limits](https://github.com/' + env.GITHUB_REPOSITORY + '/blob/' + m.tag + '/docs/TROUBLESHOOTING.md#shared-host-mdns-conflicts).\n\n' +
    'First publication: the maintainer must set the GHCR package visibility to Public before anonymous pulls work.\n';
  let release;
  try {
    release = (await github.rest.repos.getReleaseByTag({ ...context.repo, tag: m.tag })).data;
    if (!release.draft) throw new Error('Refusing to modify an already published release.');
  } catch (error) {
    if (error.status !== 404) throw error;
    release = (await github.rest.repos.createRelease({
      ...context.repo, tag_name: m.tag, target_commitish: env.GITHUB_SHA,
      name: `shairport-sonos ${m.tag}`, body, draft: true,
      prerelease: m.tag.includes('-'),
    })).data;
  }
  const assets = await github.paginate(github.rest.repos.listReleaseAssets, { ...context.repo, release_id: release.id });
  for (const name of ['compose.yaml', 'INSTALL.txt', 'SHA256SUMS']) {
    const existing = assets.find(asset => asset.name === name);
    if (existing) await github.rest.repos.deleteReleaseAsset({ ...context.repo, asset_id: existing.id });
    await github.rest.repos.uploadReleaseAsset({
      ...context.repo, release_id: release.id, name,
      data: fs.readFileSync(path.join('dist', name)),
      headers: { 'content-type': 'application/octet-stream' },
    });
  }
  const result = await github.rest.repos.updateRelease({
    ...context.repo, release_id: release.id, body, draft: false,
    prerelease: m.tag.includes('-'), make_latest: m.tag.includes('-') ? 'false' : 'legacy',
  });
  await core.summary.addHeading('shairport-sonos published')
    .addLink('GitHub release', result.data.html_url)
    .addRaw(`\n\nImage: ${m.image}:${m.tag}\n\nSet package visibility to Public on first publication.\n`).write();
}

module.exports = { metadata, validTag, verifyManifest, manifestDigest, writeAssets, publishRelease };
