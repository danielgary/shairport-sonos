const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const crypto = require('node:crypto');
const { metadata, verifyManifest, manifestDigest, writeAssets, publishRelease } = require('./release.cjs');
const env = { GITHUB_REPOSITORY: 'ExampleOwner/other-repo', GITHUB_REF_TYPE: 'tag', GITHUB_REF_NAME: 'v0.1.0', GITHUB_RUN_ID: '123', GITHUB_RUN_ATTEMPT: '2' };

test('image naming and staging tags isolate workflow attempts', () => {
  assert.deepEqual(metadata(env), { image: 'ghcr.io/exampleowner/shairport-sonos', tag: 'v0.1.0', staging: 'build-123-2' });
  assert.equal(metadata({ ...env, GITHUB_REF_NAME: 'v1.0.0-rc.1' }).tag, 'v1.0.0-rc.1');
  for (const tag of ['main', 'v01.0.0', 'v1.2', 'v1.2.3-01', 'v1.2.3-rc.01', 'v1.2.3+meta', 'v1.2.3;echo bad', 'v1.2.3\n']) {
    assert.throws(() => metadata({ ...env, GITHUB_REF_NAME: tag }));
  }
  assert.throws(() => metadata({ ...env, GITHUB_REF_TYPE: 'branch' }));
});

test('release requires both architectures with no missing or duplicate platform', () => {
  const arm = { platform: { os: 'linux', architecture: 'arm64' } };
  const amd = { platform: { os: 'linux', architecture: 'amd64' } };
  verifyManifest({ manifests: [arm, amd] });
  for (const manifests of [[], [arm], [amd, amd], [arm, amd, arm]]) assert.throws(() => verifyManifest({ manifests }));
});

test('installation files have exact digest, bounded scope and valid checksums', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'shairport-release-'));
  try {
    const image = 'ghcr.io/example/shairport-sonos';
    const digest = `sha256:${'a'.repeat(64)}`;
    writeAssets(image, digest, 'v0.1.0', dir);
    const compose = fs.readFileSync(path.join(dir, 'compose.yaml'), 'utf8');
    assert.ok(compose.includes(`image: ${image}@${digest}`));
    assert.ok(compose.includes('network_mode: host'));
    assert.ok(compose.includes('127.0.0.1:8080'));
    assert.doesNotMatch(compose, /^\s*(build|ports|privileged):/m);
    assert.ok(compose.includes('bridge-web-state:/var/lib/bridge'));
    for (const line of fs.readFileSync(path.join(dir, 'SHA256SUMS'), 'utf8').trim().split('\n')) {
      const [hash, name] = line.split('  ');
      assert.equal(hash, crypto.createHash('sha256').update(fs.readFileSync(path.join(dir, name))).digest('hex'));
    }
    assert.throws(() => writeAssets(image, 'latest', 'v0.1.0', dir));
  } finally { fs.rmSync(dir, { recursive: true, force: true }); }
});

test('manifest digest preserves exact registry bytes and is a single env-safe value', () => {
  const bytes = Buffer.from('{"manifests":[{"platform":{"os":"linux","architecture":"amd64"}},{"platform":{"os":"linux","architecture":"arm64"}}]}');
  const digest = manifestDigest(bytes);
  assert.match(digest, /^sha256:[a-f0-9]{64}$/);
  assert.notEqual(digest, manifestDigest(Buffer.concat([bytes, Buffer.from('\n')])));
  assert.throws(() => manifestDigest(Buffer.from('Name: example\nMediaType: example')));
  assert.throws(() => manifestDigest(Buffer.from('{"manifests":[]}')));
});

test('published releases cannot be overwritten', async () => {
  const github = { rest: { repos: { getReleaseByTag: async () => ({ data: { id: 42, draft: false } }) } } };
  await assert.rejects(publishRelease({ github, context: { repo: { owner: 'example', repo: 'shairport-sonos' } } }, env), /already published/);
});

async function withInstallationAssets(run) {
  const directory = fs.mkdtempSync(path.join(os.tmpdir(), 'shairport-release-api-'));
  const previousDirectory = process.cwd();
  const releaseEnv = {
    ...env, GITHUB_REF_NAME: 'v1.2.3-rc.1', GITHUB_SHA: 'b'.repeat(40),
    IMAGE_DIGEST: `sha256:${'a'.repeat(64)}`,
  };
  try {
    writeAssets(metadata(releaseEnv).image, releaseEnv.IMAGE_DIGEST, releaseEnv.GITHUB_REF_NAME, path.join(directory, 'dist'));
    process.chdir(directory);
    await run(releaseEnv);
  } finally {
    process.chdir(previousDirectory);
    fs.rmSync(directory, { recursive: true, force: true });
  }
}

function releaseAPI() {
  const state = { release: null, assets: [], calls: [], failUpload: null, nextAssetID: 1 };
  const repos = {
    getReleaseByTag: async () => {
      if (!state.release) throw Object.assign(new Error('Not found'), { status: 404 });
      return { data: { ...state.release } };
    },
    createRelease: async request => {
      state.calls.push(['create', request]);
      assert.equal(request.draft, true, 'A new release must stay draft during uploads.');
      state.release = { id: 42, ...request };
      return { data: { ...state.release } };
    },
    listReleaseAssets: async () => ({ data: [...state.assets] }),
    deleteReleaseAsset: async request => {
      state.calls.push(['delete', request]);
      assert.equal(state.release.draft, true, 'Published assets must not be modified.');
      state.assets = state.assets.filter(asset => asset.id !== request.asset_id);
    },
    uploadReleaseAsset: async request => {
      state.calls.push(['upload', request]);
      assert.equal(state.release.draft, true, 'Uploads must finish before publishing.');
      assert.deepEqual(request.data, fs.readFileSync(path.join('dist', request.name)));
      if (state.failUpload === request.name) throw new Error(`Upload failed: ${request.name}`);
      assert.equal(state.assets.some(asset => asset.name === request.name), false, 'Retry must replace duplicate asset names.');
      const asset = { id: state.nextAssetID++, name: request.name };
      state.assets.push(asset);
      return { data: asset };
    },
    updateRelease: async request => {
      state.calls.push(['publish', request]);
      assert.deepEqual(state.assets.map(asset => asset.name).sort(), ['INSTALL.txt', 'SHA256SUMS', 'compose.yaml']);
      state.release = { ...state.release, ...request, html_url: 'https://example.invalid/release' };
      return { data: state.release };
    },
  };
  const summary = {
    addHeading() { return this; }, addLink() { return this; }, addRaw() { return this; },
    async write() { state.calls.push(['summary']); },
  };
  return {
    state,
    args: {
      github: { rest: { repos }, paginate: async (method, request) => (await method(request)).data },
      context: { repo: { owner: 'ExampleOwner', repo: 'other-repo' } },
      core: { summary },
    },
  };
}

test('an upload failure at any installation asset leaves the release unpublished', async () => {
  await withInstallationAssets(async releaseEnv => {
    for (const name of ['compose.yaml', 'INSTALL.txt', 'SHA256SUMS']) {
      const { state, args } = releaseAPI();
      state.failUpload = name;
      await assert.rejects(publishRelease(args, releaseEnv), /Upload failed/);
      assert.equal(state.release.draft, true);
      assert.equal(state.calls.filter(([operation]) => operation === 'publish').length, 0);
      assert.equal(state.calls.filter(([operation]) => operation === 'summary').length, 0);
    }
  });
});

test('retry replaces partial draft assets and publishes a complete prerelease once', async () => {
  await withInstallationAssets(async releaseEnv => {
    const { state, args } = releaseAPI();
    state.failUpload = 'SHA256SUMS';
    await assert.rejects(publishRelease(args, releaseEnv), /Upload failed/);
    const partialIDs = state.assets.map(asset => asset.id);
    assert.equal(partialIDs.length, 2);

    state.failUpload = null;
    await publishRelease(args, releaseEnv);
    assert.equal(state.calls.filter(([operation]) => operation === 'create').length, 1, 'Retry must reuse the draft.');
    assert.deepEqual(state.calls.filter(([operation]) => operation === 'delete').map(([, request]) => request.asset_id), partialIDs);
    const created = state.calls.find(([operation]) => operation === 'create')[1];
    assert.equal(created.prerelease, true);
    assert.equal(created.target_commitish, releaseEnv.GITHUB_SHA);
    assert.equal(created.tag_name, releaseEnv.GITHUB_REF_NAME);
    const publications = state.calls.filter(([operation]) => operation === 'publish');
    assert.equal(publications.length, 1);
    assert.equal(publications[0][1].draft, false);
    assert.equal(publications[0][1].prerelease, true);
    assert.equal(publications[0][1].make_latest, 'false');
    assert.ok(publications[0][1].body.includes(`${metadata(releaseEnv).image}@${releaseEnv.IMAGE_DIGEST}`));
    assert.deepEqual(state.calls.slice(-2).map(([operation]) => operation), ['publish', 'summary']);
  });
});
