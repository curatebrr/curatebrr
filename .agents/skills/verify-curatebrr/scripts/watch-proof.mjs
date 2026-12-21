// SPDX-License-Identifier: GPL-2.0-or-later

import assert from "node:assert/strict"
import { spawn, execFileSync } from "node:child_process"
import { readFileSync, writeFileSync, existsSync, mkdirSync, openSync } from "node:fs"
import path from "node:path"
import { loadavg } from "node:os"
import { DatabaseSync } from "node:sqlite"

const root = process.cwd()
const helper = path.join(root, ".agents/skills/verify-curatebrr/scripts/verify.mjs")
const state = path.join(root, ".evidence/verify/instance.json")
const evidence = path.join(root, ".evidence/watch")
mkdirSync(evidence, { recursive: true })
const wait = ms => new Promise(resolve => setTimeout(resolve, ms))
const clockTicks = Number(execFileSync("getconf", ["CLK_TCK"], { encoding: "utf8" }))
const cpu = pid => {
  const stat = readFileSync(`/proc/${pid}/stat`, "utf8").split(") ")[1].split(" ")
  return (Number(stat[11]) + Number(stat[12])) / clockTicks
}
const rss = pid => Number(readFileSync(`/proc/${pid}/status`, "utf8").match(/^VmRSS:\s+(\d+)/m)[1])
const instance = () => JSON.parse(readFileSync(state, "utf8"))
const requests = run => readFileSync(path.join(run.scratch, "upstream-requests.jsonl"), "utf8").trim().split("\n").filter(Boolean).map(JSON.parse)
const query = (run, sql) => {
  const db = new DatabaseSync(path.join(run.scratch, "curatebrr.db"), { readOnly: true })
  try { db.exec("PRAGMA busy_timeout=1000"); return db.prepare(sql).get() } finally { db.close() }
}
// Only the seeded Silo import matters here. Plex Music deliberately returns 503.
function siloPoll(run) {
  // Opening another SQLite reader during backfill can block the app's commit.
  const { siloConnectionId: id } = JSON.parse(readFileSync(path.join(run.scratch, "fixture.json"), "utf8"))
  assert.ok(id, "the fixture must identify its Silo connection")
  return () => readFileSync(run.app.log, "utf8").trim().split("\n")
    .map(line => { try { return JSON.parse(line) } catch { return {} } })
    .filter(entry => entry.message === "Watch poll" && entry.connectionId === id).at(-1)
}
async function until(check, timeout = 60_000) {
  const end = Date.now() + timeout
  while (Date.now() < end) { if (await check()) return; await wait(100) }
  throw new Error("watch proof timed out")
}
async function launch(binary, count, interval = "24h") {
  const samples = []
  let startLoad, cpuStart
  const child = spawn(process.execPath, [helper, "start", "--no-build", "--binary", binary, "--watch-history", String(count), "--watch-interval", interval], { stdio: ["ignore", "pipe", "pipe"] })
  let output = ""
  child.stdout.on("data", data => output += data)
  child.stderr.on("data", data => output += data)
  let ended = false
  const completion = new Promise((resolve, reject) => child.on("exit", code => { ended = true; code === 0 ? resolve() : reject(new Error(output)) }))
  while (!ended) {
    if (existsSync(state)) { try {
      const pid = instance().app.pid
      if (cpuStart === undefined) { cpuStart = cpu(pid); startLoad = loadavg()[0] }
      samples.push(rss(pid))
    } catch {} }
    await wait(20)
  }
  await completion
  return { run: instance(), samples, output, startLoad, cpuStart }
}
function stop() { execFileSync(process.execPath, [helper, "stop"], { stdio: "inherit" }) }
async function apiCount(run) {
  const response = await fetch(`${run.origin}/auth/sign-in`, { method: "POST", headers: { "Content-Type": "application/json", Origin: run.origin }, body: JSON.stringify(run.credentials) })
  assert.equal(response.status, 200)
  const cookie = response.headers.getSetCookie().map(value => value.split(";")[0]).join("; ")
  let cursor, count = 0
  const ids = new Set()
  do {
    const response = await fetch(`${run.origin}/api/plays?limit=500${cursor ? `&before=${encodeURIComponent(cursor)}` : ""}`, { headers: { Cookie: cookie } })
    assert.equal(response.status, 200)
    const page = await response.json()
    for (const play of page.items) {
      assert(!ids.has(play.id))
      ids.add(play.id)
      // Library enrichment runs independently of the history import.
      if (play.libraryId === null) assert.equal(play.libraryName, null)
      else assert.deepEqual([play.libraryId, play.libraryName], ["movies", "Movies"])
      assert.equal(play.pausedSeconds, null)
      assert.equal(play.clientIp, null)
      assert.equal(play.measured, null)
      assert.equal(play.watchedSeconds, null)
      assert.equal(play.endPositionSeconds, 60)
    }
    count += page.items.length
    cursor = page.nextCursor
  } while (cursor)
  return count
}
export async function waitForExit(pid) {
  await until(() => {
    try { return /^State:\s+Z/m.test(readFileSync(`/proc/${pid}/status`, "utf8")) }
    catch (error) { if (error.code === "ENOENT") return true; throw error }
  })
}
async function live(binary) {
  const { run } = await launch(binary, 1200, "2s")
  try {
    const latest = siloPoll(run)
    await until(() => latest()?.ok === true)
    assert.equal(await apiCount(run), 1200)
    const initialPages = requests(run).filter(r => r.path.endsWith("/admin/playback-history") && !r.query.includes("ended_after"))
    assert.equal(initialPages.length, 6)
    process.kill(run.app.pid, "SIGTERM")
    await waitForExit(run.app.pid)
    writeFileSync(path.join(run.scratch, "watch-history.json"), JSON.stringify({ count: 1202 }))
    const out = openSync(run.app.log, "a")
    const child = spawn(path.join(run.scratch, "curatebrr"), ["--config-dir", run.scratch, "serve"], {
      detached: true, stdio: ["ignore", out, out], env: {
        ...process.env, CURATEBRR__HOST: "127.0.0.1", CURATEBRR__PORT: String(run.app.port), CURATEBRR__PUBLIC_URL: run.origin,
        CURATEBRR__ANCHOR_PATH: path.join(run.scratch, "anchor"), CURATEBRR__WATCH_POLL_INTERVAL: "2s", CURATEBRR__LOG_LEVEL: "DEBUG",
        CURATEBRR__ARR_POLL_INTERVAL: "24h", CURATEBRR__PASS_INTERVAL: "24h", CURATEBRR__COMPARE_TIME: "23:59", CURATEBRR__TIME_ZONE: "Etc/GMT",
        HTTPS_PROXY: "http://127.0.0.1:9", HTTP_PROXY: "http://127.0.0.1:9", NO_PROXY: "127.0.0.1,localhost",
      },
    })
    child.unref()
    run.app.pid = child.pid
    run.app.startTime = readFileSync(`/proc/${child.pid}/stat`, "utf8").split(") ")[1].split(" ")[19]
    writeFileSync(state, JSON.stringify(run, null, 2))
    await until(async () => { try { return await apiCount(run) === 1202 } catch { return false } })
    await wait(2200)
    assert.equal(await apiCount(run), 1202)
    await until(() => query(run, "SELECT COUNT(*) n FROM watch_plays WHERE server_kind='silo' AND library_id='movies' AND library_name='Movies'").n === 1202)
    const upstream = requests(run)
    assert(upstream.some(r => r.path.endsWith("/admin/playback-history") && r.query.includes("ended_after=")))
    assert(!upstream.some(r => r.unexpected))
    const report = { verdict: "VERIFIED", revision: run.revision, dirty: run.dirty, initial: 1200, afterRestart: 1202, initialPages: initialPages.length, interval: "2s", incrementalQueries: upstream.filter(r => r.query.includes("ended_after=")).map(r => r.query), evidence: run.evidence }
    writeFileSync(path.join(evidence, "live.json"), JSON.stringify(report, null, 2))
    console.log(JSON.stringify(report, null, 2))
  } finally { stop() }
}
async function perf(binary, trunk) {
  const baseline = await launch(trunk, 0)
  let idle
  try { await wait(2000); idle = rss(baseline.run.app.pid) } finally { stop() }
  const candidate = await launch(binary, 50000)
  const { run, samples } = candidate
  const began = Date.now()
  try {
    const latest = siloPoll(run)
    await until(() => {
      samples.push(rss(run.app.pid))
      const result = latest()
      if (result?.ok === false) throw new Error(JSON.stringify(result))
      return result?.ok === true
    }, 120_000)
    assert.equal(query(run, "SELECT COUNT(*) n FROM watch_plays").n, 50000)
    assert.notEqual(query(run, "SELECT w.backfilled_at FROM watch_sync w JOIN connections c ON c.id=w.connection_id WHERE c.kind='silo'").backfilled_at, null)
    const upstream = requests(run)
    const pages = upstream.filter(r => r.path.endsWith("/admin/playback-history"))
    assert.equal(pages.length, 250)
    assert(!upstream.some(r => r.unexpected))
    const seconds = (Date.now() - Date.parse(pages[0].at)) / 1000
    const cpuSeconds = cpu(run.app.pid) - candidate.cpuStart
    const endLoad = loadavg()[0]
    const cores = Number(execFileSync("nproc", { encoding: "utf8" }).trim())
    const timeVerdict = seconds <= 60 ? "VERIFIED" : cpuSeconds < 60 && Math.min(candidate.startLoad, endLoad) > cores ? "INCONCLUSIVE" : "NOT VERIFIED"
    const peak = Math.max(...samples)
    const growthMB = (peak - idle) * 1024 / 1_000_000
    const report = { verdict: growthMB > 30 || timeVerdict === "NOT VERIFIED" ? "NOT VERIFIED" : timeVerdict, memoryVerdict: growthMB <= 30 ? "VERIFIED" : "NOT VERIFIED", timeVerdict, cpuSeconds, cpuRegion: "process launch through committed backfill, including startup and sign-in", startLoad: candidate.startLoad, endLoad, revision: run.revision, dirty: run.dirty, trunkRevision: execFileSync("git", ["rev-parse", "origin/develop"], { encoding: "utf8" }).trim(), rows: 50000, pages: pages.length, idleRssKiB: idle, peakRssKiB: peak, growthMB, seconds, sampleCount: samples.length, sampleInterval: "20ms during launch, 100ms thereafter", timedRegion: "first history request through committed backfilled_at and 50,000 rows", method: "/proc/PID/status VmRSS, real release binaries, identical isolated seed, one run", secondsAfterReady: (Date.now() - began) / 1000, host: execFileSync("uptime", { encoding: "utf8" }).trim(), cores: execFileSync("nproc", { encoding: "utf8" }).trim(), evidence: run.evidence }
    writeFileSync(path.join(evidence, "perf.json"), JSON.stringify(report, null, 2))
    console.log(JSON.stringify(report, null, 2))
    assert.notEqual(report.verdict, "NOT VERIFIED")
  } finally { stop() }
}
if (import.meta.main) {
  const [mode, binary, trunk] = process.argv.slice(2)
  if (mode === "live") await live(path.resolve(binary))
  else if (mode === "perf") await perf(path.resolve(binary), path.resolve(trunk))
  else throw new Error("usage: watch-proof.mjs live BINARY | perf BINARY TRUNK_BINARY")
}
