#!/usr/bin/env bash
set -euo pipefail

source .github/scripts/download-tool.sh

# Everything here belongs to the job container, including subordinate IDs,
# binaries, state and daemons. Never connect to the runner host's Docker socket.
apt-get update
apt-get install -y --no-install-recommends uidmap jq
rm -rf /var/lib/apt/lists/*
printf 'root:0:65536\n' > /etc/subuid
printf 'root:0:65536\n' > /etc/subgid

download_tool https://github.com/goreleaser/goreleaser/releases/download/v2.20.0/goreleaser_Linux_x86_64.tar.gz \
  -o /tmp/goreleaser.tar.gz
echo 'd2483159e6007f814132cb56635ad30a70013dbeb813d6033a7e01adf6ae108c  /tmp/goreleaser.tar.gz' | sha256sum -c -
tar -xzf /tmp/goreleaser.tar.gz -C /usr/local/bin goreleaser
rm /tmp/goreleaser.tar.gz

download_tool https://download.docker.com/linux/static/stable/x86_64/docker-29.0.0.tgz \
  -o /tmp/docker.tgz
echo '1695ef94a692a985f64a006f55119bdee4f3e263f916d79366e6e5e70cd46590  /tmp/docker.tgz' | sha256sum -c -
tar -xzf /tmp/docker.tgz --strip-components=1 -C /usr/local/bin docker/docker
rm /tmp/docker.tgz

mkdir -p "$DOCKER_CONFIG/cli-plugins"
download_tool https://github.com/docker/buildx/releases/download/v0.30.1/buildx-v0.30.1.linux-amd64 \
  -o "$DOCKER_CONFIG/cli-plugins/docker-buildx"
echo "c37114fcd034025ec68e224657c8a5a850df472ded3ddcbca75ad3a7ebb9710d  $DOCKER_CONFIG/cli-plugins/docker-buildx" | sha256sum -c -
chmod +x "$DOCKER_CONFIG/cli-plugins/docker-buildx"

download_tool https://github.com/moby/buildkit/releases/download/v0.26.0/buildkit-v0.26.0.linux-amd64.tar.gz \
  -o /tmp/buildkit.tar.gz
echo '323debcfa2952813c680a1b6a8a6da979ddf1df6bed5863c6d72f965fba897e7  /tmp/buildkit.tar.gz' | sha256sum -c -
tar -xzf /tmp/buildkit.tar.gz --strip-components=1 -C /usr/local/bin bin/buildkitd bin/buildkit-runc bin/buildctl
rm /tmp/buildkit.tar.gz

download_tool https://github.com/opencontainers/umoci/releases/download/v0.6.0/umoci.linux.amd64 \
  -o /usr/local/bin/umoci
echo 'b51c267ec394499e42c6fde47f240b7b7dba57ea49df0b5acd304378b82a3b71  /usr/local/bin/umoci' | sha256sum -c -
chmod +x /usr/local/bin/umoci

download_tool https://github.com/google/go-containerregistry/releases/download/v0.20.7/go-containerregistry_Linux_x86_64.tar.gz \
  -o /tmp/crane.tar.gz
echo '8ef3564d264e6b5ca93f7b7f5652704c4dd29d33935aff6947dd5adefd05953e  /tmp/crane.tar.gz' | sha256sum -c -
tar -xzf /tmp/crane.tar.gz -C /usr/local/bin crane
rm /tmp/crane.tar.gz

buildkitd_config=()
if [[ -n "${BUILDKIT_DOCKER_HUB_MIRROR:-}" ]]; then
  printf '[registry."docker.io"]\n  mirrors = ["%s"]\n' "$BUILDKIT_DOCKER_HUB_MIRROR" > /tmp/curatebrr-buildkitd.toml
  buildkitd_config=(--config /tmp/curatebrr-buildkitd.toml)
fi

git config --global --add safe.directory "$GITHUB_WORKSPACE"
unshare --user --map-users=0,0,65536 --map-groups=0,0,65536 \
  --mount --propagation private \
  buildkitd "${buildkitd_config[@]}" --oci-worker-rootless --oci-worker-snapshotter=native \
    --containerd-worker=false --root /var/lib/buildkit \
    --addr unix:///tmp/buildkitd.sock > /tmp/buildkit.log 2>&1 &

docker buildx create --name curatebrr-release --driver remote \
  unix:///tmp/buildkitd.sock --use --bootstrap
