#!/usr/bin/env bash

download_tool() {
  local url="$1"
  shift
  local status=0
  curl -fsSL --retry 5 --retry-delay 5 --retry-all-errors --connect-timeout 20 "$url" "$@" || status=$?
  if [ "$status" -ne 0 ]; then
    printf 'Tool download failed: %s (curl exit %s)\n' "$url" "$status" >&2
  fi
  return "$status"
}
