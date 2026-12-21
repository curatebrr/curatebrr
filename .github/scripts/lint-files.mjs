import { spawnSync } from "node:child_process"
import { existsSync, realpathSync, statSync } from "node:fs"
import { dirname, isAbsolute, relative, resolve, sep } from "node:path"
import { fileURLToPath } from "node:url"

const root = realpathSync(resolve(dirname(fileURLToPath(import.meta.url)), "../.."))
let failed = false
const unavailable = new Set()

function skipped(tool) {
  if (unavailable.has(tool)) return
  unavailable.add(tool)
  console.error(`Edit lint skipped: ${tool} is unavailable; run make lint in a configured environment.`)
}

function check(command, args) {
  const result = spawnSync(command, args, { cwd: root, encoding: "utf8", maxBuffer: 64 * 1024 * 1024, stdio: ["ignore", "pipe", "pipe"] })
  if (result.error?.code === "ENOENT" && ["gofmt", "golangci-lint"].includes(command)) {
    skipped(command)
    return null
  }
  if (result.error || result.signal || result.status !== 0) {
    if (result.stdout) console.log(result.stdout.trimEnd())
    if (result.stderr) console.log(result.stderr.trimEnd())
    if (result.error) console.log(result.error.message)
    else if (result.signal) console.log(`${command} terminated by ${result.signal}`)
    else if (!result.stdout && !result.stderr) console.log(`${command} exited ${result.status}`)
    failed = true
    return null
  }
  return result.stdout
}

try {
  const args = process.argv.slice(2)
  const staged = args.includes("--staged")
  const paths = staged
    ? (check("git", ["diff", "--cached", "--name-only", "-z", "--diff-filter=ACMR"]) ?? "").split("\0")
    : args
  const goFiles = new Map()
  const webFiles = new Set()
  for (const path of paths) {
    if (!path) continue
    const candidate = resolve(staged ? root : process.cwd(), path)
    if (!existsSync(candidate)) continue
    const file = realpathSync(candidate)
    const name = relative(root, file)
    if (name === ".." || name.startsWith(`..${sep}`) || isAbsolute(name) || !statSync(file).isFile()) continue
    if (name.endsWith(".go")) {
      const directory = dirname(file)
      if (!goFiles.has(directory)) goFiles.set(directory, new Set())
      goFiles.get(directory).add(file)
    } else if (name.startsWith(`web${sep}`) && /\.[cm]?[jt]sx?$/.test(name)) {
      webFiles.add(file)
    }
  }
  if (goFiles.size) {
    const output = check("gofmt", ["-l", ...[...goFiles.values()].flatMap(files => [...files])])
    for (const file of output?.trim().split("\n") ?? []) {
      if (!file) continue
      console.log(`Run gofmt -w ${JSON.stringify(relative(root, file))} to apply Go formatting.`)
      failed = true
    }
    for (const files of goFiles.values()) {
      if (unavailable.has("golangci-lint")) break
      check("golangci-lint", ["run", "--config", ".golangci.yml", "--fast-only", "--allow-parallel-runners", ...files])
    }
  }
  if (webFiles.size) {
    if (!existsSync(resolve(root, "web/node_modules/.bin/biome"))) skipped("biome")
    else check(process.execPath, [resolve(root, ".github/scripts/lint-web.mjs"), "--files", ...webFiles])
  }
} catch (error) {
  console.log(error.message)
  failed = true
}
if (failed) console.log("Apply the fixes above and run make lint before pushing.")
process.exitCode = failed ? 1 : 0
