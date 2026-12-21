#!/usr/bin/env bash
# Usage: find-tested-run.sh OWNER/REPO COMMIT_SHA
# Prints the URL of an earlier successful CI run that tested the same tree as
# COMMIT_SHA, or nothing. Candidates are the commit itself (a release
# fast-forward of main) and the head of the pull request it merged (a squash
# merge into develop).
set -euo pipefail

repo=${1:?Expected OWNER/REPO}
sha=${2:?Expected the pushed commit SHA}

# Earlier CI versions tested pull request merge refs in some jobs, so their
# success does not prove the head's tree. Only runs that contain this job,
# named in .github/workflows/ci.yml, checked out the head in every job.
marker_job='Reuse an earlier full pass of this tree'

tree=$(gh api "repos/$repo/git/commits/$sha" --jq .tree.sha)
candidates=$(
  printf '%s\n' "$sha"
  gh api "repos/$repo/commits/$sha/pulls" --jq '.[] | select(.merged_at != null) | .head.sha'
)

for candidate in $candidates; do
  candidate_tree=$(gh api "repos/$repo/git/commits/$candidate" --jq .tree.sha)
  [[ "$candidate_tree" == "$tree" ]] || continue
  runs=$(gh api "repos/$repo/actions/workflows/ci.yml/runs?head_sha=$candidate&status=success&per_page=20" \
    --jq '.workflow_runs[] | "\(.id) \(.html_url)"')
  while read -r run_id run_url; do
    [[ -n "$run_id" ]] || continue
    if gh api "repos/$repo/actions/runs/$run_id/jobs?per_page=50" --jq '.jobs[].name' |
      grep -qxF "$marker_job"; then
      printf '%s\n' "$run_url"
      exit 0
    fi
  done <<< "$runs"
done
