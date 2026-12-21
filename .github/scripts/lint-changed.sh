#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."

status=0
golangci-lint run --config .golangci-diff.yml --new-from-merge-base=origin/develop --whole-files ./... || status=1
node .github/scripts/lint-web.mjs --changed || status=1
exit "$status"
