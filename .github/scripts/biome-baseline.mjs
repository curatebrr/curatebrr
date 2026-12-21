import { spawnSync } from "node:child_process"
import { cpSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { resolve } from "node:path"
import { fileURLToPath } from "node:url"


// On a branch the merge base is develop's problem, and make lint checks the branch's own tree.
export function baseGate(diagnostics, onDevelop) {
  const failing = diagnostics
    .filter(diagnostic => ["error", "fatal", "warning"].includes(diagnostic.severity))
    .map(diagnostic => diagnostic.category)
  return { failing, fail: onDevelop && failing.length > 0 }
}

function run(command, args, options = {}) {
  const result = spawnSync(command, args, { encoding: "utf8", maxBuffer: 64 * 1024 * 1024, ...options })
  if (result.error || result.signal) throw result.error ?? new Error(`${command}: ${result.signal}`)
  return result
}

function main() {
  const revision = process.argv[2]
  if (!revision) throw new Error("Pass the develop merge-base revision")
  const root = process.cwd()
  const onDevelop = run("git", ["rev-parse", "HEAD"]).stdout.trim() === revision
  const temporary = mkdtempSync(resolve(tmpdir(), "curatebrr-biome-baseline-"))
  try {
    const archive = run("git", ["archive", revision, "web"], { encoding: null })
    if (archive.status !== 0) throw new Error(archive.stderr.toString())
    const extracted = run("tar", ["-x", "-C", temporary], { input: archive.stdout })
    if (extracted.status !== 0) throw new Error(extracted.stderr)
    const web = resolve(temporary, "web")
    for (const name of ["biome.json", "biome-diff.json"]) cpSync(resolve(root, "web", name), resolve(web, name))
    rmSync(resolve(web, "eslint.config.js"), { force: true })
    symlinkSync(resolve(root, "web/node_modules"), resolve(web, "node_modules"), "dir")
    const tiers = {}
    let gate
    for (const [tier, config] of [["base", "biome.json"], ["diff", "biome-diff.json"]]) {
      const result = run(resolve(root, "web/node_modules/.bin/biome"), ["lint", ".", `--config-path=${config}`, "--reporter=json", "--max-diagnostics=none"], { cwd: web })
      const report = JSON.parse(result.stdout)
      if (result.status !== 0 && !report.diagnostics?.length) throw new Error(result.stderr || result.stdout)
      const rules = JSON.parse(readFileSync(resolve(web, config), "utf8")).linter.rules
      const counts = Object.fromEntries(Object.entries(rules).flatMap(([group, rules]) =>
        typeof rules === "object" ? Object.keys(rules).map(rule => [`lint/${group}/${rule}`, 0]) : []
      ))
      for (const diagnostic of report.diagnostics ?? []) {
        counts[diagnostic.category] = (counts[diagnostic.category] ?? 0) + 1
      }
      tiers[tier] = counts
      if (tier === "base") gate = baseGate(report.diagnostics ?? [], onDevelop)
    }
    mkdirSync(".evidence/lint", { recursive: true })
    writeFileSync(".evidence/lint/biome-baseline.json", `${JSON.stringify({ revision, ...tiers }, null, 2)}\n`)
    console.log(JSON.stringify({ revision, ...tiers }, null, 2))
    const failing = [...new Set(gate.failing)].join(", ")
    if (gate.fail) throw new Error(`Develop must pass the Biome base tier: ${failing}`)
    if (failing) console.log(`::warning::develop ${revision} fails the Biome base tier (${failing}); this branch's own tree is checked by make lint`)
  } finally {
    rmSync(temporary, { recursive: true, force: true })
  }
}

if (process.argv[1] === fileURLToPath(import.meta.url)) main()
