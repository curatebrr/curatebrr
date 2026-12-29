#!/usr/bin/env bash
# Show what changed in the code the refresh-queue model describes since the
# sync commit recorded in SKILL.md, including uncommitted edits.
#
#   scripts/drift.sh                 compare against the recorded sync commit
#   scripts/drift.sh <rev>           compare against another revision
#   scripts/drift.sh --scan FILE...  print the queue-table writers in FILEs
#   scripts/drift.sh --fingerprint   hash covered contents and current writers
#   scripts/drift.sh --check         enforce the recorded fingerprint and writers
#
# Exit 0: nothing covered changed. Exit 1: read the listed changes against the
# coverage table in SKILL.md before trusting a pass.
set -euo pipefail

covered=(
  internal/dispatch/groups.go
  internal/store/arr.go
  internal/store/lidarr.go
  internal/store/groups.go
  internal/store/runtime.go
  internal/store/compare.go
  internal/dispatch/dispatch.go
  internal/dispatch/files.go
  internal/dispatch/retry.go
  internal/store/connections.go
  internal/store/refresh_files.go
  internal/store/ui.go
  internal/dispatch/runner.go
  internal/dispatch/manual.go
  internal/dispatch/rate_limit.go
  internal/dispatch/passes.go
  internal/store/refresh.go
  internal/store/health.go
  internal/store/held.go
  internal/store/album_work.go
  internal/store/delivery.go
  internal/store/migrations/0056_refresh_delivery_receipts.sql
  internal/store/migrations/0058_owed_albums.sql
  internal/store/confirmation.go
)

# Every write to the two queue tables, as "file function: statement": each
# SQL statement, and each call to a store function that writes them, so a new
# caller of a write helper is drift too. Keep this list equal to the writer
# table in SKILL.md.
expected_writers='internal/dispatch/dispatch.go finishHeld: calls CompleteHeldRefresh
internal/dispatch/dispatch.go finishHeld: calls RecordRetrySent
internal/dispatch/dispatch.go refreshFolder: calls CompleteRefresh
internal/dispatch/dispatch.go refreshHeld: calls ClaimHeldRefresh
internal/dispatch/dispatch.go refreshServer: calls CompleteHeldRefresh
internal/dispatch/dispatch.go refreshServer: calls HoldPendingRefresh
internal/dispatch/dispatch.go refreshServer: calls HoldPendingRefresh
internal/dispatch/dispatch.go refreshServer: calls HoldPendingRefresh
internal/dispatch/dispatch.go refreshServer: calls HoldPendingRefresh
internal/dispatch/dispatch.go refreshServer: calls HoldPendingRefresh
internal/dispatch/dispatch.go refreshServer: calls HoldPendingRefresh
internal/dispatch/dispatch.go refreshServer: calls HoldPendingRefresh
internal/dispatch/dispatch.go refreshServer: calls RecordRetrySent
internal/dispatch/manual.go retireUnsentHeld: calls CompleteHeldRefresh
internal/dispatch/passes.go passFolder: calls AdvanceConfirmation
internal/store/album_work.go creditAlbums: UPDATE refresh_pending
internal/store/compare.go SaveLibraryCompare: DELETE FROM refresh_held
internal/store/compare.go SaveLibraryCompare: UPDATE refresh_held
internal/store/compare.go SaveLibraryCompare: UPDATE refresh_pending
internal/store/compare.go SaveLibraryCompare: calls mergeHeldRefresh
internal/store/compare.go SaveLibraryCompare: calls queueFolder
internal/store/confirmation.go AdvanceConfirmation: UPDATE refresh_held
internal/store/confirmation.go AdvanceConfirmation: calls mergeHeldRefresh
internal/store/confirmation.go RecordRetrySent: calls retireHold
internal/store/connections.go resetReplacedArr: DELETE FROM refresh_pending
internal/store/delivery.go record: calls creditAlbums
internal/store/groups.go writeGroups: calls cancelCompareReservations
internal/store/held.go ClaimHeldRefresh: UPDATE refresh_held
internal/store/held.go ClaimHeldRefresh: calls retireHold
internal/store/held.go CompleteHeldRefresh: calls retireHold
internal/store/held.go HoldPendingRefresh: UPDATE refresh_held
internal/store/held.go HoldPendingRefresh: calls mergeHeldRefresh
internal/store/held.go HoldRefresh: calls mergeHeldRefresh
internal/store/held.go mergeHeldRefresh: DELETE FROM refresh_held
internal/store/held.go mergeHeldRefresh: INSERT INTO refresh_held
internal/store/held.go retireHold: DELETE FROM refresh_held
internal/store/lidarr.go SaveLidarrWebhook: calls queueFolder
internal/store/lidarr.go SaveLidarrWebhook: calls queueFolder
internal/store/refresh.go CompleteRefresh: DELETE FROM refresh_pending
internal/store/refresh.go queueArrEvent: calls queueFolder
internal/store/refresh.go queueFolder: DELETE FROM refresh_pending
internal/store/refresh.go queueFolder: INSERT INTO refresh_pending
internal/store/ui.go ResetMismatch: UPDATE refresh_held
internal/store/ui.go ResetMismatch: calls mergeHeldRefresh
internal/store/ui.go RestoreManualMismatch: calls retireHold
internal/store/ui.go cancelCompareReservations: calls retireHold'

# scan FILE... prints "file function: statement" for every SQL write to the
# two queue tables, and "file function: calls NAME" for every call to a store
# function that writes them. Statements may span lines and use any case. The
# function is the nearest preceding top-level func (blank for a .sql file).
# Declarations are skipped: the name in a func line, or an interface method whose
# parameters name context.Context.
scan() {
  perl -0777 -ne '
    my @out;
    while (/\b(INSERT(?:\s+OR\s+\w+)?\s+INTO|REPLACE\s+INTO|DELETE\s+FROM|UPDATE(?:\s+OR\s+\w+)?)\s+(refresh_(?:pending|held))\b/gi) {
      my ($op, $table, $at) = (uc $1, lc $2, $-[0]);
      $op =~ s/\s+/ /g;
      push @out, [$at, "$op $table"];
    }
    while (/\b(retireHold|mergeHeldRefresh|queueFolder|HoldPendingRefresh|CompleteRefresh|CompleteHeldRefresh|ClaimHeldRefresh|RecordRetrySent|AdvanceConfirmation|cancelCompareReservations|creditAlbums)\(([^\n]*)/g) {
      my ($name, $args, $at) = ($1, $2, $-[0]);
      my $from = rindex($_, "\n", $at) + 1;
      next if substr($_, $from, $at - $from) =~ /^func (?:\([^)]*\) )?$/ || $args =~ /context\.Context/;
      push @out, [$at, "calls $name"];
    }
    my $src = $_;
    for my $hit (sort { $a->[0] <=> $b->[0] } @out) {
      my @fns = substr($src, 0, $hit->[0]) =~ /^func (?:\([^)]*\) )?(\w+)/mg;
      print "$ARGV ", ($fns[-1] // ""), ": $hit->[1]\n";
    }' "$@"
}

# writers scans every Go and SQL file under internal, tracked or untracked,
# except tests.
writers() {
  git ls-files --cached --others --exclude-standard -- internal |
    grep -E '\.(go|sql)$' | grep -v '_test\.go$' | sort -u |
    while read -r file; do [ -f "$file" ] && scan "$file"; done | sort
}

fingerprint() {
  (
    export LC_ALL=C
    for file in "${covered[@]}"; do
      cat "$file" || return
      printf '\0'
    done
    writers
  ) | sha256sum | cut -d ' ' -f 1
}

if [ "${1:-}" = --scan ]; then
  shift
  scan "$@"
  exit
fi

root=$(git -C "$(dirname "$0")" rev-parse --show-toplevel)
cd "$root"
skill=.agents/skills/verify-refresh-queue/SKILL.md
sync_commit() {
  local rev
  rev=$(sed -n 's/^Sync commit: `\([^`]*\)`.*/\1/p' "$skill")
  if [ "$rev" = root ]; then
    git rev-list --first-parent --max-parents=0 HEAD
  else
    printf '%s\n' "$rev"
  fi
}

if [ "${1:-}" = --fingerprint ]; then
  fingerprint
  exit
fi

if [ "${1:-}" = --check ]; then
  recorded=$(sed -n 's/^Sync fingerprint: \([0-9a-f]\{64\}\)$/\1/p' "$skill")
  actual=$(LC_ALL=C writers)
  if current=$(fingerprint) && [ "$current" = "$recorded" ] && [ "$actual" = "$expected_writers" ]; then
    echo "Refresh-queue model fingerprint and writers match."
    exit 0
  fi

  echo "Refresh-queue model drift: fingerprint or writer list differs."
  base=origin/develop
  if ! git rev-parse --verify "$base^{commit}" >/dev/null 2>&1; then
    base=$(sync_commit)
  fi
  echo "Covered files changed relative to $base:"
  git diff --name-only "$base" -- "${covered[@]}"
  if [ "$actual" != "$expected_writers" ]; then
    diff <(echo "$expected_writers") <(echo "$actual") | sed -n 's/^< /  gone: /p; s/^> /  new:  /p' || true
  fi
  echo "Follow $skill \"Update the model for an intended change\" (or record \"no effect\" if the change alters nothing the model describes)."
  echo "Run check.sh and mutants.py, then paste drift.sh --fingerprint into SKILL.md as Sync fingerprint: <hex>."
  exit 1
fi

sync=${1:-$(sync_commit)}
if [ -z "$sync" ]; then
  echo "No sync commit found in $skill" >&2
  exit 2
fi

status=0
echo "Sync commit: $sync"
echo
echo "Commits touching covered files since the sync commit:"
log=$(git log --oneline "$sync"..HEAD -- "${covered[@]}")
if [ -n "$log" ]; then echo "$log"; status=1; else echo "  none"; fi
echo
echo "Covered files that differ from the sync commit (committed or not):"
diff=$(git diff --stat "$sync" -- "${covered[@]}")
if [ -n "$diff" ]; then echo "$diff"; status=1; else echo "  none"; fi
echo
echo "Writers of refresh_pending and refresh_held:"
actual=$(writers)
if [ "$actual" = "$expected_writers" ]; then
  echo "  unchanged ($(wc -l <<<"$actual") write sites)"
else
  diff <(echo "$expected_writers") <(echo "$actual") | sed -n 's/^< /  gone: /p; s/^> /  new:  /p'
  status=1
fi
exit "$status"
