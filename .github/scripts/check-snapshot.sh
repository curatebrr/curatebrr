#!/usr/bin/env bash
set -euo pipefail

# Usage: check-snapshot.sh oci-archive:/path/to/image.tar EXPECTED_VERSION
#    or: check-snapshot.sh ghcr.io/curatebrr/curatebrr@sha256:... EXPECTED_VERSION
image_source=${1:?Expected an OCI archive or digest-pinned GHCR image}
export EXPECTED_VERSION=${2:?Expected the image version}
export PROOF_DIR
PROOF_DIR=$(mktemp -d /tmp/curatebrr-proof.XXXXXX)
mkdir -p .evidence/release "$PROOF_DIR/image"
proof_pid=
cleanup() {
  if [ -n "$proof_pid" ]; then
    buildkit-runc --root "$PROOF_DIR/runc" kill curatebrr-proof TERM || true
    wait "$proof_pid" || true
    buildkit-runc --root "$PROOF_DIR/runc" delete --force curatebrr-proof || true
    cat .evidence/release/container.log
  fi
  rm -rf "$PROOF_DIR"
}
trap cleanup EXIT

case "$image_source" in
  oci-archive:*) tar -xf "${image_source#oci-archive:}" -C "$PROOF_DIR/image" ;;
  *)
    if [[ ! "$image_source" =~ ^ghcr\.io/curatebrr/curatebrr@sha256:[a-f0-9]{64}$ ]]; then
      echo 'Expected the published GHCR image pinned by sha256 digest' >&2
      exit 1
    fi
    crane pull --platform linux/amd64 --format=oci "$image_source" "$PROOF_DIR/image"
    ;;
esac
printf '%s\n' "$image_source" > .evidence/release/image-source.txt

# Give the exported manifest a local name for umoci. The manifest and layers
# remain unchanged. Disable attestations in GoReleaser so this is one image.
node <<'JS'
const fs = require('node:fs');
const indexPath = `${process.env.PROOF_DIR}/image/index.json`;
const index = JSON.parse(fs.readFileSync(indexPath));
if (index.manifests.length !== 1) throw new Error('Expected one image');
const manifest = index.manifests[0];
manifest.annotations ??= {};
manifest.annotations['org.opencontainers.image.ref.name'] = 'proof';
fs.writeFileSync(indexPath, JSON.stringify(index));
fs.writeFileSync('.evidence/release/image-digest.txt', manifest.digest + '\n');
JS
umoci unpack --image "$PROOF_DIR/image:proof" "$PROOF_DIR/bundle"

# The job already has an isolated network and mapped-root user namespace.
# Keep that network to request /health from the job. Avoid runner cgroup
# writes, as in BuildKit; retain the image's command, environment and cwd.
node <<'JS'
const fs = require('node:fs');
const configPath = `${process.env.PROOF_DIR}/bundle/config.json`;
const config = JSON.parse(fs.readFileSync(configPath));
config.process.terminal = false;
config.linux.namespaces = config.linux.namespaces.filter(ns => ns.type !== 'network');
delete config.linux.resources;
delete config.linux.cgroupsPath;
config.mounts = config.mounts.filter(mount => mount.type !== 'cgroup');
// Linux refuses a fresh sysfs mount in this user namespace while sharing
// the job's network. Reuse the job's existing sysfs read-only instead.
config.mounts = config.mounts.map(mount => mount.type === 'sysfs'
  ? { ...mount, type: 'bind', source: '/sys', options: ['rbind', 'nosuid', 'noexec', 'nodev', 'ro'] }
  : mount);
fs.writeFileSync(configPath, JSON.stringify(config));
JS

buildkit-runc --root "$PROOF_DIR/runc" --rootless=true run \
  --no-new-keyring --bundle "$PROOF_DIR/bundle" curatebrr-proof > .evidence/release/container.log 2>&1 &
proof_pid=$!

node <<'JS'
const fs = require('node:fs');
const assert = require('node:assert/strict');
(async () => {
  const deadline = Date.now() + 30000;
  let response;
  while (Date.now() < deadline) {
    try {
      response = await fetch('http://127.0.0.1:7477/health', { signal: AbortSignal.timeout(1000) });
      if (response.ok) break;
    } catch {}
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  assert.ok(response?.ok, 'Image did not become healthy within 30 seconds');
  const health = await response.json();
  fs.writeFileSync('.evidence/release/health.json', JSON.stringify(health) + '\n');
  assert.equal(health.status, 'ok');
  assert.equal(health.version, process.env.EXPECTED_VERSION);
  const page = await fetch('http://127.0.0.1:7477/');
  assert.equal(page.status, 200);
  const html = await page.text();
  const assetPath = html.match(/src="([^\"]+\.js)"/)?.[1];
  assert.ok(assetPath, 'Image must embed the built web UI');
  const asset = await fetch(new URL(assetPath, 'http://127.0.0.1:7477/'));
  assert.equal(asset.status, 200);
  assert.match(asset.headers.get('content-type'), /javascript/);
  console.log('PASS: image /health =', JSON.stringify(health), 'and embedded UI asset responds');
})().catch(error => { console.error(error); process.exitCode = 1; });
JS

# Check compiler settings on both the actual image binary and the distribution.
go version -m "$PROOF_DIR/bundle/rootfs/usr/local/bin/curatebrr" | tee .evidence/release/image-binary-build.txt
grep -F -- '-trimpath=true' .evidence/release/image-binary-build.txt
grep -F 'CGO_ENABLED=0' .evidence/release/image-binary-build.txt

binary=dist/curatebrr_linux_amd64_v1/curatebrr
cmp "$binary" "$PROOF_DIR/bundle/rootfs/usr/local/bin/curatebrr"
test "$("$binary" --version)" = "curatebrr version $EXPECTED_VERSION"
go version -m "$binary" | tee .evidence/release/binary-build.txt
grep -F -- '-trimpath=true' .evidence/release/binary-build.txt
grep -F 'CGO_ENABLED=0' .evidence/release/binary-build.txt
