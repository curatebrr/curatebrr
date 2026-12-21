#!/usr/bin/env bash
set -euo pipefail

root=$(pwd)
baseline=$(mktemp -d)
trap 'rm -rf "$baseline"' EXIT
revision=$(git merge-base HEAD origin/develop)
git archive "$revision" | tar -x -C "$baseline"
cp .golangci.yml .golangci-diff.yml "$baseline/"
cp -R web/dist "$baseline/web/"
mkdir -p "$root/.evidence/lint"
cd "$baseline"
golangci-lint run --config .golangci.yml --issues-exit-code=0 \
  --output.text.path=/dev/null --output.json.path="$root/.evidence/lint/base.json" ./...
golangci-lint run --config .golangci-diff.yml --issues-exit-code=0 \
  --output.text.path=/dev/null --output.json.path="$root/.evidence/lint/diff.json" ./...
cd "$root"
node --input-type=module - "$revision" <<'JS'
import fs from "node:fs"

const counts = { revision: process.argv[2] }
for (const [tier, linters] of Object.entries({
  base: ["errcheck", "govet", "staticcheck", "ineffassign", "unused", "copyloopvar", "errorlint", "fatcontext", "gocritic", "loggercheck", "misspell", "noctx", "perfsprint", "prealloc", "rowserrcheck", "testifylint", "unconvert", "whitespace", "gofmt", "goimports"],
  diff: ["gosec", "revive"],
})) {
  const report = JSON.parse(fs.readFileSync(`.evidence/lint/${tier}.json`, "utf8"))
  counts[tier] = Object.fromEntries(linters.map(linter => [`${linter}:*`, 0]))
  for (const issue of report.Issues ?? []) {
    const linter = issue.FromLinter
    let rule = "*"
    if (["revive", "gocritic", "testifylint", "govet", "perfsprint"].includes(linter)) {
      rule = issue.Text.match(/^([\w-]+):/)?.[1] ?? "*"
    } else if (linter === "gosec") {
      rule = issue.Text.match(/\bG\d{3}\b/)?.[0] ?? "*"
    } else if (linter === "staticcheck") {
      rule = issue.Text.match(/\b(?:SA|ST|S|QF)\d{4}\b/)?.[0] ?? "*"
    }
    if (rule !== "*" && counts[tier][`${linter}:*`] === 0) delete counts[tier][`${linter}:*`]
    const key = `${linter}:${rule}`
    counts[tier][key] = (counts[tier][key] ?? 0) + 1
  }
  counts[tier] = Object.fromEntries(Object.entries(counts[tier]).sort(([a], [b]) => a.localeCompare(b)))
}
fs.writeFileSync(".evidence/lint/counts.json", `${JSON.stringify(counts, null, 2)}\n`)
console.log(JSON.stringify(counts, null, 2))
JS
node .github/scripts/biome-baseline.mjs "$revision"
