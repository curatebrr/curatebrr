#!/usr/bin/env bash
# Model-check the refresh queue (model/RefreshQueue.tla) with TLC.
#
#   scripts/check.sh                    every config, including both pause checks
#   scripts/check.sh Safety             one config, model/Safety.cfg
#   scripts/check.sh --model DIR NAME   check a copied model with DIR/NAME.cfg
#
# TLC is tla2tools 1.7.4, checked against its SHA-256 and cached outside the
# repository. Java is a local java 11+ or, without one, a pinned Docker image.
# Exit status is 0 only when every config reports no error.
set -euo pipefail

here=$(cd "$(dirname "$0")/.." && pwd)
model="$here/model"
cache="${CURATEBRR_FORMAL_CACHE:-$HOME/.cache/curatebrr-formal}"
jar_name=tla2tools-1.7.4.jar
jar_url=https://github.com/tlaplus/tlaplus/releases/download/v1.7.4/tla2tools.jar
jar_sha=936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88
image=eclipse-temurin:17-jre-jammy@sha256:c6a5dd70fb24f4e07ef88cbda8efb613a5a649a1af071a41de8eaabd1ee6b5da

mkdir -p "$cache"
if ! echo "$jar_sha  $cache/$jar_name" | sha256sum -c --status 2>/dev/null; then
  curl -fsSL -o "$cache/$jar_name.tmp" "$jar_url"
  if ! echo "$jar_sha  $cache/$jar_name.tmp" | sha256sum -c --status; then
    echo "tla2tools.jar does not match its pinned SHA-256" >&2
    exit 2
  fi
  mv "$cache/$jar_name.tmp" "$cache/$jar_name"
fi

# tlc DIR CFG prints TLC's output for the model under DIR/CFG.
tlc() {
  local dir=$1 cfg=$2 module=RefreshQueue
  if [[ $cfg == Destinations.cfg || $cfg == Albums.cfg ]]; then module=${cfg%.cfg}; fi
  local opts=(-XX:+UseParallelGC tlc2.TLC -workers auto -cleanup -config "$cfg" "$module.tla")
  if command -v java >/dev/null && java -version 2>&1 | grep -qE 'version "(1[1-9]|[2-9][0-9])'; then
    local states
    states=$(mktemp -d)
    (cd "$dir" && java -cp "$cache/$jar_name" "${opts[@]}" -metadir "$states")
    rm -rf "$states"
  else
    docker run --rm -v "$dir":/m -v "$cache":/t -w /m "$image" \
      java -cp "/t/$jar_name" "${opts[@]}" -metadir /tmp/states
  fi
}

check() {
  local dir=$1 name=$2 out
  out=$(mktemp)
  echo "== $name"
  tlc "$dir" "$name.cfg" >"$out" 2>&1 || true
  grep -E '^Error:|is violated|^Model checking completed|distinct states found, 0|^Finished in' "$out" || true
  if grep -q '^Model checking completed. No error has been found.' "$out"; then
    rm -f "$out"
    return 0
  fi
  echo "TLC output kept at $out" >&2
  return 1
}

if [ "${1:-}" = --model ]; then
  check "$(cd "$2" && pwd)" "$3"
  exit
fi

status=0
names=("$@")
[ ${#names[@]} -eq 0 ] && names=(Albums Destinations Pause Safety TwoServers Liveness)
for name in "${names[@]}"; do
  check "$model" "$name" || status=1
done
exit "$status"
