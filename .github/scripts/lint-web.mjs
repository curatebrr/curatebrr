import { spawnSync } from "node:child_process"
import { existsSync, readFileSync } from "node:fs"
import { dirname, relative, resolve } from "node:path"
import { fileURLToPath } from "node:url"

const root = resolve(dirname(fileURLToPath(import.meta.url)), "../..")
const web = resolve(root, "web")
const biome = resolve(web, "node_modules/.bin/biome")

function run(command, args, options = {}) {
  const result = spawnSync(command, args, { cwd: root, encoding: "utf8", maxBuffer: 64 * 1024 * 1024, ...options })
  if (result.error) throw result.error
  if (result.signal) throw new Error(`${command} terminated by ${result.signal}`)
  return result
}

function git(args) {
  const result = run("git", args)
  if (result.status !== 0) throw new Error(result.stderr)
  return result.stdout
}

try {
  const mode = process.argv[2]
  const explicit = mode === "--files"
  const given = explicit ? [...new Set(process.argv.slice(3).map(path => relative(root, resolve(path))))] : []
  if (explicit && !given.length) throw new Error("Pass file paths after --files.")
  if (mode && !explicit && !["--changed", "--base"].includes(mode)) throw new Error(`Unknown option: ${mode}`)
  let failed = false
  if (mode !== "--changed") {
    const names = explicit ? given.map(path => relative(web, resolve(root, path))) : ["."]
    const base = run(biome, ["lint", "--config-path=biome.json", "--error-on-warnings", "--max-diagnostics=none", ...names], { cwd: web })
    process.stdout.write(base.stdout)
    process.stderr.write(base.stderr)
    failed = base.status !== 0
  }
  const revision = explicit || mode === "--base" ? null : git(["merge-base", "HEAD", "origin/develop"]).trim()
  const files = mode === "--base" ? [] : explicit ? given : [...new Set([
    ...git(["diff", "--name-only", "--no-renames", "--diff-filter=ACM", "-z", revision, "--", "web"]).split("\0"),
    ...git(["ls-files", "--others", "--exclude-standard", "-z", "--", "web"]).split("\0"),
  ])]
  for (const path of files) {
    if (!/\.[cm]?[jt]sx?$/.test(path) || !existsSync(resolve(root, path))) continue
    const source = readFileSync(resolve(root, path), "utf8")
    if (!explicit) {
      const tracked = git(["ls-files", "--", path]).trim()
      if (tracked && !git(["diff", "--name-only", "--no-renames", revision, "--", path]).trim()) continue
    }
    const name = relative(web, resolve(root, path))
    const lint = run(biome, ["lint", "--config-path=biome-diff.json", "--reporter=json", "--max-diagnostics=none", name], { cwd: web })
    const report = JSON.parse(lint.stdout)
    if (lint.status !== 0 && !report.diagnostics?.length) throw new Error(lint.stderr || lint.stdout)
    for (const diagnostic of report.diagnostics ?? []) {
      if (!["error", "fatal", "warning"].includes(diagnostic.severity)) continue
      const start = diagnostic.location?.start?.line ?? 1
      console.error(`${path}:${start}: ${diagnostic.category}: ${diagnostic.message}`)
      failed = true
    }
    const format = run(biome, ["format", `--stdin-file-path=${name}`], { cwd: web, input: source })
    if (format.status !== 0) throw new Error(format.stderr)
    if (format.stdout === source) continue
    console.error(`${path}: format: Run pnpm --dir web exec biome format --write ${JSON.stringify(name)} to apply Biome formatting.`)
    failed = true
  }
  process.exitCode = failed ? 1 : 0
} catch (error) {
  console.error(error.message)
  process.exitCode = 1
}
