#!/usr/bin/env bash
set -euo pipefail

source .github/scripts/download-tool.sh
mkdir -p /tmp/golangci-lint
download_tool https://github.com/golangci/golangci-lint/releases/download/v2.15.0/golangci-lint-2.15.0-linux-amd64.tar.gz \
  -o /tmp/golangci-lint.tar.gz
echo '9b7fe6a6bf6334b98decf8d86b11415ea7889afdabdd1959fdce23af2a9ebcea  /tmp/golangci-lint.tar.gz' | sha256sum -c -
tar -xzf /tmp/golangci-lint.tar.gz --strip-components=1 -C /tmp/golangci-lint golangci-lint-2.15.0-linux-amd64/golangci-lint
rm /tmp/golangci-lint.tar.gz
echo /tmp/golangci-lint >> "$GITHUB_PATH"
