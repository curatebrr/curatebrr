#!/usr/bin/env bash
set -euo pipefail

tmdb=${CURATEBRR_TMDB_PROJECT_KEY:-}
fanart=${CURATEBRR_FANART_PROJECT_KEY:-}
unset CURATEBRR_TMDB_PROJECT_KEY CURATEBRR_FANART_PROJECT_KEY
if [[ ! $tmdb =~ ^[a-zA-Z0-9_-]+$ || ! $fanart =~ ^[a-zA-Z0-9_-]+$ ]]; then
  echo "Release requires both TMDB and Fanart.tv project API keys" >&2
  exit 1
fi

dir=$(mktemp -d /tmp/curatebrr-keys.XXXXXXXX)
trap 'rm -rf "$dir"' EXIT
printf 'package config\nconst projectTMDBKey = "%s"\nconst projectFanartKey = "%s"\n' \
  "$tmdb" "$fanart" > "$dir/project_keys.go"
printf '{"Replace":{"internal/config/project_keys.go":"%s/project_keys.go"}}\n' \
  "$dir" > "$dir/overlay.json"
export GOFLAGS="${GOFLAGS:-} -overlay=$dir/overlay.json"
"$@"
