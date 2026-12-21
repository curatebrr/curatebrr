import assert from "node:assert/strict"
import { spawnSync } from "node:child_process"
import { chmodSync, copyFileSync, mkdirSync, mkdtempSync, readFileSync, renameSync, rmSync, symlinkSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { dirname, resolve } from "node:path"
import { fileURLToPath } from "node:url"

const root = resolve(dirname(fileURLToPath(import.meta.url)), "../..")
process.chdir(root)
const measurements = []
const { command } = JSON.parse(readFileSync(".edit-lint.json", "utf8"))
mkdirSync(".evidence/lint", { recursive: true })
const scratch = mkdtempSync(resolve(".evidence/lint/hook-"))
const webProbe = "web/lint-hook-probe.ts"

function run(command, args, options = {}) {
  const result = spawnSync(command, args, { cwd: root, encoding: "utf8", ...options })
  assert.ifError(result.error)
  assert.equal(result.signal, null)
  return result
}

function invoke(files, expected, env = process.env, missingTools = []) {
  const paths = Array.isArray(files) ? files : [files]
  const start = performance.now()
  const result = run(command[0], [...command.slice(1), ...paths], { env, stdio: ["ignore", "pipe", "pipe"] })
  const elapsed = Math.round(performance.now() - start)
  assert.equal(result.status, expected, result.stdout + result.stderr)
  if (expected === 1) {
    assert.ok(result.stdout.trim(), "Findings must reach the after-edit hook on stdout")
    assert.match(result.stdout, /run make lint before pushing\.\n$/)
  } else {
    assert.equal(result.stdout, "")
  }
  const notices = missingTools.map(tool => `Edit lint skipped: ${tool} is unavailable; run make lint in a configured environment.`)
  assert.deepEqual(result.stderr.trim() ? result.stderr.trim().split("\n") : [], notices)
  measurements.push({ file: paths.join(", "), expectedExit: expected, actualExit: result.status, milliseconds: elapsed, diagnostic: result.stdout, notices: result.stderr })
  return result
}

function git(args, options = {}) {
  const result = run("git", args, options)
  assert.equal(result.status, 0, result.stderr)
  return result.stdout.trim()
}

function hook(name, expected, env) {
  const start = performance.now()
  const result = run("/bin/sh", [`.githooks/${name}`], { env })
  assert.equal(result.status, expected, result.stdout + result.stderr)
  measurements.push({ file: `.githooks/${name}`, expectedExit: expected, actualExit: result.status, milliseconds: Math.round(performance.now() - start), diagnostic: result.stdout, notices: result.stderr })
  return result
}

try {
  const nodeOnly = resolve(scratch, "node-only")
  mkdirSync(nodeOnly)
  symlinkSync(process.execPath, resolve(nodeOnly, "node"))
  invoke("cmd/curatebrr/main.go", 0, { ...process.env, PATH: nodeOnly }, ["gofmt", "golangci-lint"])
  const gofmt = run("which", ["gofmt"]).stdout.trim()
  symlinkSync(gofmt, resolve(nodeOnly, "gofmt"))
  invoke("cmd/curatebrr/main.go", 0, { ...process.env, PATH: nodeOnly }, ["golangci-lint"])
  const biome = "web/node_modules/.bin/biome"
  renameSync(biome, `${biome}.hook-check`)
  try {
    invoke("web/src/main.tsx", 0, process.env, ["biome"])
  } finally {
    renameSync(`${biome}.hook-check`, biome)
  }
  const gitPath = run("which", ["git"]).stdout.trim()
  symlinkSync(gitPath, resolve(nodeOnly, "git"))
  const make = resolve(nodeOnly, "make")
  writeFileSync(make, '#!/bin/sh\n[ "$#" -eq 1 ] && [ "$1" = lint ] || exit 9\nexit "$LINT_PROBE_STATUS"\n')
  chmodSync(make, 0o755)
  for (const status of [0, 1]) {
    hook("pre-push", status, { ...process.env, PATH: nodeOnly, LINT_PROBE_STATUS: String(status) })
  }
  invoke("cmd/curatebrr/main.go", 0)
  invoke("cmd/curatebrr/main.go", 0)
  invoke("internal/dispatch/runner_test.go", 0)
  invoke("web/src/main.tsx", 0)
  invoke("web/src/main.tsx", 0)
  const outside = resolve(mkdtempSync(resolve(tmpdir(), "lint-outside-")), "probe.go")
  writeFileSync(outside, "package lintprobe\nfunc value()int{return 1}\n")
  try {
    invoke(["README.md", outside, "missing.go"], 0)
  } finally {
    rmSync(dirname(outside), { recursive: true, force: true })
  }
  const first = resolve(scratch, "first/probe.go")
  const second = resolve(scratch, "second/probe.go")
  mkdirSync(dirname(first))
  mkdirSync(dirname(second))
  const ineffassign = "package lintprobe\n\nfunc value() int {\n\tx := 1\n\tx = 2\n\treturn x\n}\n"
  writeFileSync(first, ineffassign)
  assert.match(invoke(first, 1).stdout, /ineffassign/)
  writeFileSync(second, ineffassign)
  const grouped = invoke([first, second], 1)
  assert.match(grouped.stdout, /first\/probe.go/)
  assert.match(grouped.stdout, /second\/probe.go/)
  assert.equal((grouped.stdout.match(/\(ineffassign\)/g) ?? []).length, 2)
  writeFileSync(first, "package lintprobe\nfunc value()int{return 1}\n")
  assert.match(invoke(first, 1).stdout, /gofmt -w/)
  writeFileSync(webProbe, "const unused = 1\n")
  assert.match(invoke(webProbe, 1).stdout, /noUnusedVariables/)
  invoke("web/src/main.tsx", 0)
  writeFileSync(webProbe, "export const lintHookProbe=1\n")
  assert.match(invoke(["web/src/main.tsx", webProbe], 1).stdout, /web\/lint-hook-probe.ts: format:/)

  const brokenTools = resolve(scratch, "broken-tools")
  mkdirSync(brokenTools)
  const brokenGofmt = resolve(brokenTools, "gofmt")
  writeFileSync(brokenGofmt, "#!/bin/sh\nprintf 'probe tool failure' >&2\nexit 2\n")
  chmodSync(brokenGofmt, 0o755)
  assert.match(invoke("cmd/curatebrr/main.go", 1, { ...process.env, PATH: `${brokenTools}:${process.env.PATH}` }).stdout, /probe tool failure\nApply the fixes/)

  const realIndex = resolve(git(["rev-parse", "--git-path", "index"]))
  const originalIndex = readFileSync(realIndex)
  const index = resolve(scratch, "index")
  copyFileSync(realIndex, index)
  const env = { ...process.env, GIT_INDEX_FILE: index }
  git(["read-tree", "HEAD"], { env })
  assert.equal(hook("pre-commit", 0, env).stdout, "")
  git(["add", "-f", "--", first], { env })
  assert.match(hook("pre-commit", 1, env).stdout, /gofmt -w/)
  assert.deepEqual(readFileSync(realIndex), originalIndex, "Hook probes must leave the real index untouched")
} finally {
  rmSync(scratch, { recursive: true, force: true })
  rmSync(webProbe, { force: true })
  writeFileSync(".evidence/lint/hook.json", `${JSON.stringify(measurements, null, 2)}\n`)
  console.log(JSON.stringify(measurements, null, 2))
}
