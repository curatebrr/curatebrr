#!/usr/bin/env bash
set -euo pipefail

script=$(realpath .github/scripts/release-image.sh)
fixture=$(mktemp -d)
trap 'rm -rf "$fixture"' EXIT
digest=sha256:$(printf 'a%.0s' {1..64})
other=sha256:$(printf 'b%.0s' {1..64})
image=ghcr.io/curatebrr/curatebrr

metadata() {
  jq -n --arg name "$image:$1" --arg digest "$2" \
    '[{type: "Docker Image", name: $name, extra: {Digest: $digest}}]' > "$fixture/artifacts.json"
}
expect_success() {
  local actual
  actual=$(bash "$script" v0.1.0 "$1" "$fixture/artifacts.json" 2> "$fixture/log")
  test "$actual" = "$image@$digest"
}
expect_failure() {
  if bash "$script" v0.1.0 "$1" "$fixture/artifacts.json" > "$fixture/output" 2> "$fixture/log"; then
    echo 'Expected digest verification to fail' >&2
    exit 1
  fi
  test ! -s "$fixture/output"
}

metadata v0.1.0 "$digest"
expect_success "$digest"
metadata 0.0.0-ci-amd64 "$other"
expect_success "$digest"
grep -F 'No matching GoReleaser metadata' "$fixture/log"
echo '[]' > "$fixture/artifacts.json"
expect_success "$digest"
metadata v0.1.0 "$other"
expect_failure "$digest"
grep -F 'does not match registry digest' "$fixture/log"
metadata v0.1.0 "$digest"
expect_failure sha256:invalid
grep -F 'Expected a sha256 manifest digest' "$fixture/log"
metadata v0.1.0 ''
expect_failure "$digest"
echo 'not json' > "$fixture/artifacts.json"
expect_failure "$digest"
echo 'PASS: matching, missing, mismatched and malformed digest metadata'
