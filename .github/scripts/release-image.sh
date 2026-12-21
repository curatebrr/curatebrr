#!/usr/bin/env bash
set -euo pipefail

tag=${1:?Expected an image tag}
digest=${2:?Expected the registry digest}
artifacts=${3:?Expected the GoReleaser artifacts file}
image=ghcr.io/curatebrr/curatebrr

if [[ ! "$digest" =~ ^sha256:[a-f0-9]{64}$ ]]; then
  echo 'Expected a sha256 manifest digest from the registry' >&2
  exit 1
fi

# Published manifests and snapshot images can have different metadata names.
# The registry digest is authoritative; matching metadata must agree with it.
metadata=$(jq -c --arg name "$image:$tag" \
  '[.[] | select(.type == "Docker Image" and .name == $name)]' "$artifacts")
if [ "$(jq 'length' <<< "$metadata")" -eq 0 ]; then
  echo "No matching GoReleaser metadata for $image:$tag; using registry digest $digest" >&2
elif ! jq -e --arg digest "$digest" \
  'all(.[]; .extra.Digest == $digest)' <<< "$metadata" > /dev/null; then
  echo "GoReleaser metadata digest does not match registry digest for $image:$tag" >&2
  exit 1
fi

printf '%s@%s\n' "$image" "$digest"
