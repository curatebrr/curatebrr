#!/usr/bin/env bash
# Check content drift and queue-table writer detection.
#
#   scripts/test-drift.sh
#
# Exit 0 when every case passes. Leaves the checkout unchanged: the end-to-end
# case runs in a temporary detached worktree of HEAD.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
drift="$here/drift.sh"
tmp=$(mktemp -d)
root=$(git -C "$here" rev-parse --show-toplevel)
worktree="$tmp/worktree"
cleanup() {
  git -C "$root" worktree remove --force "$worktree" >/dev/null 2>&1 || true
  rm -rf "$tmp"
}
trap cleanup EXIT

failed=0
expect() {
  local name=$1 want=$2 got=$3
  if [ "$got" = "$want" ]; then
    echo "ok    $name"
  else
    printf 'FAIL  %s\n  want: %s\n  got:  %s\n' "$name" "$want" "$got"
    failed=1
  fi
}

cat >"$tmp/writer.go" <<'GO'
package store

func (s *Store) oneLine() { s.db.Exec(`DELETE FROM refresh_pending WHERE id = ?`) }

func (s *Store) split() {
	s.db.Exec(`delete from
		refresh_held`)
}

func lower() { _ = "insert or replace into refresh_pending (id) values (1)" }

func reader() { _ = `SELECT id FROM refresh_pending`; _ = `UPDATE refresh_pending_other SET x = 1` }

type queue interface {
	CompleteRefresh(context.Context, []PendingRefresh) error
}

func viaHelper() { _ = mergeHeldRefresh(ctx, tx, "silo", "/m/Film", now) }

func viaPass() { _, _ = db.AdvanceConfirmation(ctx, previous, next) }

func viaSettings() { _ = cancelCompareReservations(ctx, tx) }
GO
expect "one-line, split, lowercase and OR REPLACE writers, a helper call, no interface method" \
  "$tmp/writer.go oneLine: DELETE FROM refresh_pending
$tmp/writer.go split: DELETE FROM refresh_held
$tmp/writer.go lower: INSERT OR REPLACE INTO refresh_pending
$tmp/writer.go viaHelper: calls mergeHeldRefresh
$tmp/writer.go viaPass: calls AdvanceConfirmation
$tmp/writer.go viaSettings: calls cancelCompareReservations" \
  "$(bash "$drift" --scan "$tmp/writer.go")"

printf 'UPDATE refresh_held\n  SET retry = FALSE;\n' >"$tmp/0099_reset.sql"
expect "migration writer" "$tmp/0099_reset.sql : UPDATE refresh_held" \
  "$(bash "$drift" --scan "$tmp/0099_reset.sql")"

git -C "$root" worktree add --detach --quiet "$worktree" HEAD
cp "$drift" "$worktree/.agents/skills/verify-refresh-queue/scripts/drift.sh"
cp "$root/.agents/skills/verify-refresh-queue/SKILL.md" "$worktree/.agents/skills/verify-refresh-queue/SKILL.md"
git -C "$worktree" update-index --assume-unchanged .agents/skills/verify-refresh-queue/scripts/drift.sh
check="$worktree/.agents/skills/verify-refresh-queue/scripts/drift.sh"
skill="$worktree/.agents/skills/verify-refresh-queue/SKILL.md"
record_fingerprint() {
  local fingerprint
  fingerprint=$(bash "$check" --fingerprint)
  sed -i "s/^Sync fingerprint: .*/Sync fingerprint: $fingerprint/" "$skill"
}

status=0
out=$(bash "$check" --check) || status=$?
expect "unchanged tree passes the fingerprint check" "0" "$status"
expect "fingerprint is independent of checkout location" "$(bash "$drift" --fingerprint)" \
  "$(bash "$check" --fingerprint)"

printf '\n' >>"$worktree/internal/dispatch/dispatch.go"
status=0
out=$(bash "$check" --check) || status=$?
expect "whitespace-only covered edit fails the fingerprint check" "1" "$status"
expect "changed covered file is listed" "internal/dispatch/dispatch.go" \
  "$(grep -Fx 'internal/dispatch/dispatch.go' <<<"$out" || true)"
record_fingerprint
status=0
out=$(bash "$check" --check) || status=$?
expect "recorded fingerprint with matching writers passes" "0" "$status"
printf 'package store\n\nfunc (s *Store) wipe() {\n\ts.db.Exec(`DELETE FROM\n\trefresh_pending`)\n}\n' \
  >"$worktree/internal/store/wipe.go"
status=0
out=$(bash "$worktree/.agents/skills/verify-refresh-queue/scripts/drift.sh") || status=$?
expect "untracked split writer fails the drift check" "1" "$status"
expect "untracked split writer is listed" "  new:  internal/store/wipe.go wipe: DELETE FROM refresh_pending" \
  "$(grep '^  new:' <<<"$out" || true)"

record_fingerprint
status=0
out=$(bash "$check" --check) || status=$?
expect "new writer fails even with its fingerprint recorded" "1" "$status"
expect "fingerprint check lists the new writer" "  new:  internal/store/wipe.go wipe: DELETE FROM refresh_pending" \
  "$(grep '^  new:' <<<"$out" || true)"
rm "$worktree/internal/store/wipe.go"
record_fingerprint
status=0
out=$(bash "$check" --check) || status=$?
expect "recorded fingerprint passes again when writers match" "0" "$status"

exit "$failed"
