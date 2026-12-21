import { execFileSync } from "node:child_process"
import { lstatSync, mkdirSync, readFileSync, writeFileSync } from "node:fs"
import ts from "../../web/node_modules/typescript/lib/typescript.js"

const counts = JSON.parse(execFileSync("go", ["run", ".github/scripts/count-go-comments.go"], { encoding: "utf8" }))
const files = execFileSync("git", ["ls-files", "-z"], { encoding: "utf8" }).split("\0").filter(Boolean)
const excluded = /SPDX-|copyright|^!?\/|^(?:go:|nolint|biome-|@ts-|c8 |istanbul |shellcheck |shfmt:)|^(?:copied|adapted|derived|based) from|^source:/i

for (const file of files) {
  if (file.endsWith(".go") || /(?:pnpm-lock\.yaml|\.json|\.md|\.sum|\.mod|\.png|LICENSE|\.gitkeep)$/.test(file)) continue
  // A symlink, such as a .claude/skills link to its .agents skill, is counted at its target.
  if (lstatSync(file).isSymbolicLink()) continue
  const source = readFileSync(file, "utf8")
  const lines = new Set()
  const add = (text, start) => {
    if (/SPDX-|copyright/i.test(text)) return
    let line = source.slice(0, start).split("\n").length
    for (const part of text.split("\n")) {
      const content = part.replace(/^\s*(?:\/\/|\/\*|\*|#|--|<!--)?\s*/, "").replace(/\*\/\s*$|-->\s*$/, "").trim()
      if (content && !excluded.test(content)) lines.add(line)
      line++
    }
  }
  if (/\.[cm]?[jt]sx?$/.test(file)) {
    const tree = ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true)
    const visit = node => {
      for (const position of [node.pos, node.end]) {
        for (const range of [...ts.getLeadingCommentRanges(source, position) ?? [], ...ts.getTrailingCommentRanges(source, position) ?? []]) {
          add(source.slice(range.pos, range.end), range.pos)
        }
      }
      ts.forEachChild(node, visit)
    }
    visit(tree)
  } else if (/\.css$/.test(file)) {
    for (const match of source.matchAll(/\/\*[\s\S]*?\*\//g)) add(match[0], match.index)
  } else if (/\.html$/.test(file)) {
    for (const match of source.matchAll(/<!--[\s\S]*?-->/g)) add(match[0], match.index)
  } else {
    for (const match of source.matchAll(/^\s*(?:#(?!\!)|--\s|\/\/).*$/gm)) add(match[0], match.index)
  }
  counts[file] = lines.size
}

const report = {
  revision: execFileSync("git", ["rev-parse", "HEAD"], { encoding: "utf8" }).trim(),
  unit: "nonblank explanatory comment lines per tracked source or configuration file",
  excludes: ["license/provenance headers", "tool directives and shebangs", "exported Go API and package documentation", "documentation, dependency metadata and binary files"],
  files: Object.fromEntries(Object.entries(counts).sort(([a], [b]) => a.localeCompare(b))),
}
mkdirSync(".evidence/lint", { recursive: true })
writeFileSync(".evidence/lint/comments.json", `${JSON.stringify(report, null, 2)}\n`)
console.log(JSON.stringify(report, null, 2))
