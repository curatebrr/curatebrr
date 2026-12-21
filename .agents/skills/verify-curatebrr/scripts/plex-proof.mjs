// SPDX-License-Identifier: GPL-2.0-or-later

import assert from "node:assert/strict"
import { spawn, execFileSync } from "node:child_process"
import { readFileSync, writeFileSync, mkdirSync, openSync, closeSync } from "node:fs"
import { loadavg } from "node:os"
import path from "node:path"
import { DatabaseSync } from "node:sqlite"
import { waitForExit } from "./watch-proof.mjs"

const helper = path.resolve(".agents/skills/verify-curatebrr/scripts/verify.mjs")
const state = path.resolve(".evidence/verify/instance.json")
const evidence = path.resolve(".evidence/plex")
mkdirSync(evidence, { recursive: true })
const wait = ms => new Promise(resolve => setTimeout(resolve, ms))
const instance = () => JSON.parse(readFileSync(state, "utf8"))
const requests = run => readFileSync(path.join(run.scratch, "upstream-requests.jsonl"), "utf8").trim().split("\n").filter(Boolean).map(JSON.parse)
const query = (run, sql) => {
  const db = new DatabaseSync(path.join(run.scratch, "curatebrr.db"), { readOnly: true })
  try { db.exec("PRAGMA busy_timeout=1000"); return db.prepare(sql).all() } finally { db.close() }
}
const cpu = pid => {
  const stat = readFileSync(`/proc/${pid}/stat`, "utf8").split(") ")[1].split(" ")
  const hz = Number(execFileSync("getconf", ["CLK_TCK"], { encoding: "utf8" }))
  return (Number(stat[11]) + Number(stat[12])) / hz
}
export async function until(check, timeout = 60_000) {
  const end = Date.now() + timeout
  while (Date.now() < end) {
    try { if (await check()) return }
    catch (error) { if (error.code !== "ERR_SQLITE_ERROR" || error.errcode !== 5) throw error }
    await wait(100)
  }
  throw new Error("Plex proof timed out")
}
function verify(...args) {
  execFileSync(process.execPath, [helper, ...args], { stdio: "inherit" })
}
function restart(run, interval, signal = "SIGKILL") {
  process.kill(run.app.pid, signal)
  return waitForExit(run.app.pid).then(() => {
    const out = openSync(run.app.log, "a")
    const child = spawn(path.join(run.scratch, "curatebrr"), ["--config-dir", run.scratch, "serve"], {
      detached: true, stdio: ["ignore", out, out], env: {
        PATH: process.env.PATH, HOME: process.env.HOME,
        CURATEBRR__LOG_LEVEL: "DEBUG", CURATEBRR__HOST: "127.0.0.1", CURATEBRR__PORT: String(run.app.port), CURATEBRR__PUBLIC_URL: run.origin,
        CURATEBRR__ANCHOR_PATH: path.join(run.scratch, "anchor"), CURATEBRR__WATCH_POLL_INTERVAL: "24h", CURATEBRR__WATCH_PLEX_POLL_INTERVAL: interval,
        CURATEBRR__ARR_POLL_INTERVAL: "24h", CURATEBRR__PASS_INTERVAL: "24h", CURATEBRR__COMPARE_TIME: "23:59", CURATEBRR__TIME_ZONE: "Etc/GMT",
        HTTPS_PROXY: "http://127.0.0.1:9", HTTP_PROXY: "http://127.0.0.1:9", NO_PROXY: "127.0.0.1,localhost",
      },
    })
    closeSync(out)
    child.unref()
    run.app.pid = child.pid
    run.app.startTime = readFileSync(`/proc/${child.pid}/stat`, "utf8").split(") ")[1].split(" ")[19]
    writeFileSync(state, JSON.stringify(run, null, 2))
  })
}
async function apiPlays(run) {
  const response = await fetch(`${run.origin}/auth/sign-in`, { method: "POST", headers: { "Content-Type": "application/json", Origin: run.origin }, body: JSON.stringify(run.credentials) })
  assert.equal(response.status, 200)
  const cookie = response.headers.getSetCookie().map(value => value.split(";")[0]).join("; ")
  const result = await fetch(`${run.origin}/api/plays?short=show`, { headers: { Cookie: cookie } })
  assert.equal(result.status, 200)
  return (await result.json()).items
}
async function live(binary, phase = 0.5, withRestart = false, reportEvery = 0) {
  verify("start", "--no-build", "--binary", binary, "--watch-history", "2", "--plex-interval", "10s")
  let report = { verdict: "NOT VERIFIED", phase, restart: withRestart ? "SIGKILL during pause" : "none", positionReports: reportEvery ? `every ${reportEvery}s` : "every poll" }
  const name = `live-phase-${phase}${withRestart ? "-restart" : ""}${reportEvery ? `-reports-${reportEvery}s` : ""}.json`
  try {
    verify("fixture", "plex-watch")
    const run = instance()
    report = { ...report, revision: run.revision, dirty: run.dirty, pollInterval: "10s", evidence: run.evidence }
    const sessionReads = () => requests(run).filter(r => r.path === "/plex-watch/status/sessions")
    await until(() => sessionReads().length >= 2)
    const lastPoll = Date.parse(sessionReads().at(-1).at)
    const startedAt = lastPoll + 10000 - phase * 1000
    writeFileSync(path.join(run.scratch, "plex-watch.json"), JSON.stringify({ startedAt, reportEvery }))
    let firstSample
    await until(() => { firstSample = query(run, "SELECT * FROM plex_streams")[0]; return firstSample !== undefined })
    report.firstSample = firstSample
    report.startedAt = new Date(startedAt).toISOString()
    console.log(`phase ${phase}: first observed offset ${firstSample.last_position}s`)
    if (withRestart) {
      await wait(Math.max(0, startedAt + 170000 - Date.now()))
      let beforeRestart
      await until(() => { beforeRestart = query(run, "SELECT * FROM plex_streams")[0]; return beforeRestart !== undefined })
      assert.equal(beforeRestart.last_state, "paused")
      report.beforeRestart = beforeRestart
      report.beforeRestartPid = run.app.pid
      await restart(run, "10s")
      report.afterRestartPid = run.app.pid
      await until(() => query(run, "SELECT * FROM plex_streams")[0]?.started_at === beforeRestart.started_at)
      console.log(`phase ${phase}: restarted after SIGKILL`)
    }
    await wait(Math.max(0, startedAt + 382000 - Date.now()))
    await until(() => query(run, "SELECT * FROM watch_plays WHERE source='recorder'").length === 1)
    const plays = await apiPlays(run)
    const plex = plays.filter(p => p.serverKind === "plex")
    report.plays = plays
    report.wallSeconds = (Date.now() - startedAt) / 1000
    const upstream = requests(run)
    const sessions = sessionReads()
    report.sessionRequests = sessions.length
    report.identityRequests = upstream.filter(r => r.path === "/plex-watch/identity").length
    report.unexpected = upstream.filter(r => r.unexpected).length
    assert.equal(plex.length, 1)
    assert.equal(plays.filter(p => p.serverKind === "silo").length, 2)
    const play = plex[0]
    report.watchedSeconds = play.watchedSeconds
    report.pausedSeconds = play.pausedSeconds
    assert.equal(play.startPositionSeconds, 0)
    assert.equal(play.measured, true)
    assert.equal(play.completed, true)
    assert.equal(play.viewerName, "Shared viewer")
    assert.equal(play.serverId, "verify-watch-machine")
    assert.equal(play.musicBrainzId, "proof-recording")
    await until(() => query(run, "SELECT * FROM plex_streams").length === 0)
    assert(sessions.length > 0)
    assert(sessions.every(r => r.hasCredential && r.status === 200))
    assert.equal(report.unexpected, 0)
    report.watchedOfPlayed = play.watchedSeconds / 300
    report.watchedOfSpan = play.watchedSeconds / (play.endPositionSeconds - play.startPositionSeconds)
    // A client reporting every poll must match the 300s played. A slower reporter must land within 5% of both the 300s played and its own span,
    // and never count the same time as both watched and paused, so its watched and paused time stay within the 360s it was played and paused.
    if (reportEvery) {
      assert(Math.abs(report.watchedOfPlayed - 1) <= 0.05, JSON.stringify(play))
      assert(Math.abs(report.watchedOfSpan - 1) <= 0.05, JSON.stringify(play))
      assert(play.watchedSeconds + play.pausedSeconds <= 360.5, JSON.stringify(play))
    } else assert(Math.abs(play.watchedSeconds - 300) <= 10, JSON.stringify(play))
    assert(Math.abs(play.pausedSeconds - 60) <= 10, JSON.stringify(play))
    // The stub's track reaches its 300s end 360s after it starts, and the play ends at the last poll that saw it.
    report.endBeforeTrackEnd = (startedAt + 360000 - Date.parse(play.endedAt)) / 1000
    assert(report.endBeforeTrackEnd >= 0 && report.endBeforeTrackEnd <= 10, JSON.stringify(play))
    report.verdict = "VERIFIED"
  } catch (error) {
    report.error = error.stack || String(error)
  } finally {
    writeFileSync(path.join(evidence, name), JSON.stringify(report, null, 2))
    console.log(JSON.stringify(report, null, 2))
    verify("stop")
  }
  return report
}
async function plexamp(binary) {
  verify("start", "--no-build", "--binary", binary)
  let report = { verdict: "NOT VERIFIED", pollInterval: "10s" }
  try {
    verify("doctor", "--binary", binary)
    verify("fixture", "plex-watch")
    const run = instance()
    report = { ...report, revision: run.revision, dirty: run.dirty, evidence: run.evidence, binarySha256: run.binarySha256 }
    const config = { plexamp: true, track: "3120", viewer: "1", state: "playing", offset: 0, video: true, viewed: [] }
    const frame = () => writeFileSync(path.join(run.scratch, "plex-watch.json"), JSON.stringify(config))
    const rows = () => query(run, "SELECT * FROM plex_streams WHERE session_key='39'")
    const stored = () => query(run, "SELECT p.*,v.native_id AS viewer_native_id FROM watch_plays p JOIN watch_viewers v ON v.id=p.viewer_id WHERE p.source='recorder' ORDER BY p.id")
    const sample = async (offset, state = "playing") => {
      config.offset = offset; config.state = state; frame()
      await until(() => rows()[0]?.rating_key === config.track && rows()[0]?.last_position === offset && rows()[0]?.last_state === state)
      return rows()[0]
    }
    const viewed = (track, viewer) => config.viewed.push({ ratingKey: track, accountID: Number(viewer), viewedAt: Math.floor(Date.now() / 1000) })
    const first = await sample(0)
    assert(first.session_id)
    assert.equal(first.player_id, "proof-phone")
    assert.equal(first.viewer_native_id, "1")
    assert.equal(first.stream_location, "local")
    await until(() => query(run, "SELECT * FROM plex_streams").length === 2)
    const progress = await sample(10)
    config.sessionId = "appeared-midstream"
    const gained = await sample(20)
    assert.equal(gained.session_id, first.session_id)
    assert.equal(gained.started_at, first.started_at)
    assert.equal(gained.start_position_seconds, 0)
    assert(gained.watched_seconds > progress.watched_seconds)
    assert.equal(stored().length, 0)
    config.sessionId = "changed-midstream"
    const changed = await sample(30)
    assert.equal(changed.session_id, first.session_id)
    delete config.sessionId
    const lost = await sample(40)
    assert.equal(lost.session_id, first.session_id)
    assert.equal(stored().length, 0)
    report.sessionChanges = { first, gained, changed, lost }
    const before = await sample(40, "paused")
    await restart(run, "10s")
    await until(() => rows()[0]?.last_seen_at > before.last_seen_at)
    const after = rows()[0]
    assert.equal(after.session_id, first.session_id)
    assert.equal(after.started_at, first.started_at)
    assert.equal(after.player_id, first.player_id)
    report.restart = { before, after, pid: run.app.pid }
    await sample(50)
    viewed("3120", "1")
    config.track = "3121"
    const second = await sample(0)
    assert.notEqual(second.session_id, first.session_id)
    await until(() => stored().length === 1)
    const original = stored()[0]
    await sample(10)
    viewed("3121", "1")
    config.ended = true; config.video = false; frame()
    await until(() => query(run, "SELECT * FROM plex_streams").length === 0)
    assert.equal(stored().length, 3)
    config.ended = false; config.track = "3122"; config.viewer = "42"
    const reused = await sample(0)
    assert.notEqual(reused.session_id, first.session_id)
    assert.notEqual(reused.session_id, second.session_id)
    await sample(10)
    viewed("3122", "42")
    config.ended = true; frame()
    await until(() => query(run, "SELECT * FROM plex_streams").length === 0)
    const plays = await apiPlays(run)
    const tracks = plays.filter(p => p.mediaType === "track")
    assert.equal(tracks.length, 3)
    for (const track of tracks) {
      assert.equal(track.libraryId, "4")
      assert.equal(track.libraryName, "Music")
    }
    assert.equal(new Set(tracks.map(p => p.nativeId)).size, 3)
    for (const [track, viewer] of [["3120", "1"], ["3121", "1"], ["3122", "42"]]) {
      const play = stored().filter(p => p.native_item_id === track)
      assert.equal(play.length, 1)
      assert.equal(play[0].viewer_native_id, viewer)
      assert.equal(play[0].completed, 1)
      assert(play[0].watched_seconds > 0)
    }
    assert.deepEqual(stored()[0], original)
    assert.equal(plays.filter(p => p.mediaType === "movie" && p.source === "recorder").length, 1)
    const log = readFileSync(run.app.log, "utf8")
    report.malformedWarnings = log.split("\n").filter(line => line.includes("Skipping malformed Plex stream")).length
    assert.equal(report.malformedWarnings, 0)
    assert(log.includes('"level":"debug"'), "processes emit debug logs")
    report.plays = stored()
    report.apiPlays = plays
    report.sessionReads = requests(run).filter(r => r.path === "/plex-watch/status/sessions")
    assert.equal(requests(run).filter(r => r.unexpected).length, 0)
    report.verdict = "VERIFIED"
  } catch (error) {
    report.error = error.stack || String(error)
  } finally {
    writeFileSync(path.join(evidence, "plexamp.json"), JSON.stringify(report, null, 2))
    console.log(JSON.stringify(report, null, 2))
    verify("stop")
  }
  assert.equal(report.verdict, "VERIFIED", "See .evidence/plex/plexamp.json")
}
async function production(binary) {
  const phases = []
  for (const [phase, restart, reportEvery] of [[0.5, false, 0], [9, true, 0], [0.5, false, 15], [9, false, 15]]) phases.push(await live(binary, phase, restart, reportEvery))
  const report = { verdict: phases.every(r => r.verdict === "VERIFIED") ? "VERIFIED" : "NOT VERIFIED", phases }
  writeFileSync(path.join(evidence, "production.json"), JSON.stringify(report, null, 2))
  assert.equal(report.verdict, "VERIFIED", "See production.json for exact failed phase measurements")
}
async function measure(label) {
  const run = instance()
  const began = Date.now(), before = cpu(run.app.pid), startLoad = loadavg(), count = requests(run).length
  await wait(300000)
  const wall = (Date.now() - began) / 1000, seconds = cpu(run.app.pid) - before, upstream = requests(run).slice(count)
  const sessions = upstream.filter(r => r.path.endsWith("/status/sessions"))
  assert.equal(sessions.filter(r => r.status !== 200).length, 0)
  assert.equal(upstream.filter(r => r.unexpected).length, 0)
  const cores = Number(execFileSync("nproc")), endLoad = loadavg()
  const plexReads = upstream.filter(r => r.path.startsWith("/plex-watch/"))
  const report = { startedAt: new Date(began).toISOString(), endedAt: new Date().toISOString(), plexRequests: plexReads.length, plexRequestsPerMinute: plexReads.length / wall * 60, identityRequests: plexReads.filter(r => r.path.endsWith("/identity")).length, requestsInWindow: upstream, label, revision: run.revision, dirty: run.dirty, wallSeconds: wall, cpuSeconds: seconds, averageCPUPercent: seconds / wall * 100, startLoad, endLoad, cores, requests: upstream.length, sessionRequests: sessions.length, sessionsPerMinute: sessions.length / wall * 60, failures: 0, unexpected: 0, method: "one five-minute steady-state run, release binary, one seeded Plex connection; /proc utime+stime over wall time", evidence: run.evidence }
  report.cpuVerdict = Math.max(startLoad[0], endLoad[0]) > cores ? "INCONCLUSIVE" : report.averageCPUPercent <= 1 ? "VERIFIED" : "NOT VERIFIED"
  report.requestVerdict = (label === "trunk" || sessions.length > 0) && report.sessionsPerMinute <= 6 ? "VERIFIED" : "NOT VERIFIED"
  writeFileSync(path.join(evidence, `perf-${label}.json`), JSON.stringify(report, null, 2))
  console.log(JSON.stringify(report, null, 2))
  assert.notEqual(report.cpuVerdict, "NOT VERIFIED")
  assert.equal(report.requestVerdict, "VERIFIED")
}
async function perf(binary, label) {
  verify("start", "--no-build", "--binary", binary, "--watch-history", "2")
  try {
    verify("fixture", "plex-watch")
    await restart(instance(), "10s", "SIGTERM")
    await wait(11000)
    await measure(label)
  } finally { verify("stop") }
}
if (import.meta.main) {
const [mode, binary, label] = process.argv.slice(2)
if (mode === "plexamp") await plexamp(path.resolve(binary))
else if (mode === "production") await production(path.resolve(binary))
else if (mode === "live") { const r = await live(path.resolve(binary), Number(label || 0.5), process.argv[5] === "restart", Number(process.argv[6] || 0)); assert.equal(r.verdict, "VERIFIED") }
else if (mode === "perf") await perf(path.resolve(binary), label || "recorder")
else if (mode === "measure") await measure(binary)
else throw new Error("usage: plex-proof.mjs plexamp BINARY | production BINARY | live BINARY [PHASE] [restart|steady] [REPORT_EVERY] | perf BINARY [LABEL] | measure LABEL")

}
