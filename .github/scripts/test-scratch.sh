#!/usr/bin/env bash
set -euo pipefail
shopt -s nullglob

claim_scratch() {
  [[ $OSTYPE == linux* && -z ${TMPDIR:-} ]] || return 1
  [[ $(stat -f -c %T /dev/shm 2>/dev/null) == tmpfs ]] || return 1

  if [[ $1 == verify ]]; then
    scratch=$(mktemp -d /dev/shm/curatebrr-verify-XXXXXXXX) || return 1
  else
    [[ -z ${GOTMPDIR:-} ]] || return 1
    # Go includes TMPDIR in the test cache key. Keep the path stable per checkout.
    local prefix slot
    prefix=/dev/shm/curatebrr-test-$UID-$(stat -c '%d-%i' .) || return 1
    local occupied=("$prefix"-*)
    for ((slot = 0; slot <= ${#occupied[@]}; slot++)); do
      scratch=$prefix-$slot
      if mkdir -m 700 "$scratch" 2>/dev/null; then return 0; fi
    done
    return 1
  fi
}

has_room() {
  local runs=(/dev/shm/curatebrr-{test,verify}-*) blocks size available_kib
  local scratch_mib=$((${#runs[@]} * 512)) reserve_mib=2048
  read -r blocks size < <(stat -f -c '%a %S' /dev/shm) || return 1
  available_kib=$(awk '/^MemAvailable:/ {print $2}' /proc/meminfo) || return 1
  (( blocks * size / 1048576 >= scratch_mib && available_kib / 1024 >= scratch_mib + reserve_mib ))
}

if claim_scratch "$1"; then
  trap 'rm -rf -- "$scratch"' EXIT
  if ! has_room; then
    trap - EXIT
    rmdir "$scratch"
  elif [[ $1 == verify ]]; then
    if cp /bin/true "$scratch/probe" && "$scratch/probe" 2>/dev/null; then
      rm "$scratch/probe"
      printf '%s\n' "$scratch"
      trap - EXIT
    fi
    exit 0
  else
    build_tmp=$(go env GOTMPDIR)
    if [[ -z $build_tmp ]]; then
      # Go reads GOENV for builds. Exporting GOTMPDIR would also redirect t.TempDir.
      settings=$(go env GOENV)
      export GOENV=$scratch/go.env
      if [[ -f $settings ]]; then cat -- "$settings" > "$GOENV"; fi
      printf '\nGOTMPDIR=/tmp\n' >> "$GOENV"
    fi
    if [[ $1 == go && ${2:-} == test && -z ${GOMAXPROCS:-} ]] &&
      cpus=$(nproc 2>/dev/null) && (( cpus > 2 )); then
      packages=$((cpus / 2))
      flags=$(go env GOFLAGS)
      # Go applies flags in order, so a caller's -p takes precedence.
      export GOFLAGS="-p=$((packages < 2 ? 2 : packages))${flags:+ $flags}"
    fi
    TMPDIR=$scratch "$@"
    exit 0
  fi
fi

if [[ $1 != verify ]]; then exec "$@"; fi
