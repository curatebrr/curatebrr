#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."

if ! golangci-lint version --short | grep -qx '2.15.0'; then
  echo 'Use golangci-lint v2.15.0, the version pinned in CI.' >&2
  exit 1
fi
if ! git rev-parse --verify origin/develop >/dev/null 2>&1; then
  echo 'Fetch develop before linting: git fetch origin develop' >&2
  exit 1
fi

status=0
mapfile -d '' files < <(git ls-files -z -- '*.go')
unformatted=$(gofmt -l "${files[@]}")
if [ -n "$unformatted" ]; then
  printf 'Run gofmt -w on these files:\n%s\n' "$unformatted" >&2
  status=1
fi
golangci-lint run --config .golangci.yml ./... || status=1
bash .github/scripts/lint-changed.sh || status=1

trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'trap "" HUP INT TERM; kill %+ 2>/dev/null || true; wait' EXIT
go build -trimpath ./... &
build_pid=$!
bash .github/scripts/check-skill-links.sh || status=1
cd ./web
node ../.github/scripts/lint-web.mjs --base || status=1
./node_modules/.bin/tsc -b || status=1
wait "$build_pid" || status=1
trap - EXIT HUP INT TERM

if [ "$status" -ne 0 ]; then
  echo 'Handle unchecked errors, apply the diagnostic fixes above, and run make lint again before pushing.' >&2
fi
exit "$status"
