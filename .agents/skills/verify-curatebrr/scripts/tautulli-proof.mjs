// SPDX-License-Identifier: GPL-2.0-or-later

import { request, until } from "./tautulli-request.mjs"
import assert from "node:assert/strict"
import { execFileSync, spawn } from "node:child_process"
import { readFileSync, writeFileSync, mkdirSync, openSync, closeSync } from "node:fs"
import { cpus, loadavg } from "node:os"
import path from "node:path"
import { DatabaseSync } from "node:sqlite"
import { waitForExit } from "./watch-proof.mjs"

const helper = path.resolve(".agents/skills/verify-curatebrr/scripts/verify.mjs")
const statePath = path.resolve(".evidence/verify/instance.json")
const evidence = path.resolve(".evidence/tautulli")
mkdirSync(evidence, { recursive: true })
const verify = (...args) => execFileSync(process.execPath, [helper, ...args], { stdio: "inherit" })
const cpu = pid => { const p = readFileSync(`/proc/${pid}/stat`, "utf8").split(") ")[1].split(" "); return (Number(p[11]) + Number(p[12])) / Number(execFileSync("getconf", ["CLK_TCK"], { encoding: "utf8" })) }
const requests = run => readFileSync(path.join(run.scratch, "upstream-requests.jsonl"), "utf8").trim().split("\n").filter(Boolean).map(JSON.parse)
async function restart(run, deadline) {
  process.kill(run.app.pid, "SIGKILL"); await waitForExit(run.app.pid)
  const log = openSync(run.app.log, "a")
  const child = spawn(path.join(run.scratch, "curatebrr"), ["--config-dir", run.scratch, "serve"], { detached: true, stdio: ["ignore", log, log], env: {
    PATH: process.env.PATH, HOME: process.env.HOME, CURATEBRR__LOG_LEVEL: "DEBUG", CURATEBRR__HOST: "127.0.0.1", CURATEBRR__PORT: String(run.app.port), CURATEBRR__PUBLIC_URL: run.origin,
    CURATEBRR__ANCHOR_PATH: path.join(run.scratch, "anchor"), CURATEBRR__WATCH_POLL_INTERVAL: "24h", CURATEBRR__WATCH_PLEX_POLL_INTERVAL: "24h", CURATEBRR__ARR_POLL_INTERVAL: "24h", CURATEBRR__PASS_INTERVAL: "24h", CURATEBRR__COMPARE_TIME: "23:59", CURATEBRR__TIME_ZONE: "Etc/GMT",
    HTTPS_PROXY: "http://127.0.0.1:9", HTTP_PROXY: "http://127.0.0.1:9", NO_PROXY: "127.0.0.1,localhost",
  } }); closeSync(log); child.unref(); run.app.pid = child.pid
  run.app.startTime = readFileSync(`/proc/${child.pid}/stat`, "utf8").split(") ")[1].split(" ")[19]
  writeFileSync(statePath, JSON.stringify(run, null, 2)); await until(async healthDeadline => { try { return (await request(run.origin + "/health", {}, 15000, healthDeadline)).ok } catch { return false } }, 300, deadline)
}
const [mode = "live", binary = "bin/curatebrr"] = process.argv.slice(2)
writeFileSync(path.join(evidence, `${mode}.json`), JSON.stringify({ verdict: "NOT VERIFIED", mode, attempt: new Date().toISOString() }))
verify("start", "--no-build", "--binary", path.resolve(binary), "--watch-history", "2", "--plex-interval", "24h")
let run = JSON.parse(readFileSync(statePath, "utf8"))
try {
  verify("fixture", "tautulli")
  const count = mode === "perf" ? 100000 : 2500
  writeFileSync(path.join(run.scratch, "tautulli.json"), JSON.stringify({ count, straddle: mode !== "perf", malformed: mode !== "perf", modernEpisodes: mode !== "perf" }))
  if (mode === "perf") { const db = new DatabaseSync(path.join(run.scratch, "curatebrr.db")); db.exec("PRAGMA busy_timeout=5000; DELETE FROM watch_plays WHERE source='recorder'"); db.close() }
  const login = await request(run.origin + "/auth/sign-in", { method: "POST", headers: { "Content-Type": "application/json", Origin: run.origin }, body: JSON.stringify(run.credentials) }); assert.equal(login.status, 200)
  const cookie = login.headers.getSetCookie().map(v => v.split(";")[0]).join("; ")
  const api = async (method, route, deadline) => { const r = await request(run.origin + route, { method, headers: { Cookie: cookie, Origin: run.origin } }, 15000, deadline); assert(r.ok, `${method} ${route} ${r.status}`); return r.json() }
  const source = (await api("GET", "/api/connections")).find(c => c.kind === "tautulli")
  const endpoint = `/api/watch/tautulli/${source.id}`
  if (mode !== "perf") {
    const db = new DatabaseSync(path.join(run.scratch, "curatebrr.db"))
    db.exec("PRAGMA busy_timeout=5000")
    db.prepare(`INSERT INTO series_requests SELECT 'tautulli-series',u.id,c.id,c.arr_generation,393189,1,'/server/library/TV Shows',?,'[1]',0,?,1,'[]','accepted','','',?,? FROM users u JOIN connections c ON c.kind='sonarr' LIMIT 1`).run(
      JSON.stringify({ id: 3, tvdbId: 393189, title: "Andor", seasons: [] }), JSON.stringify({ total: 2, current: 0, downloading: 0, episodes: [] }), new Date().toISOString(), new Date().toISOString())
    db.close()
  }
  const loadBefore = loadavg(), cpuBefore = cpu(run.app.pid), before = performance.now()
  await api("POST", endpoint)
  let killed = false, deleted = false, status
  await until(async deadline => {
    status = await api("GET", endpoint, deadline)
    assert.notEqual(status.status, "error", status.error)
    if ((mode === "deletion" || mode === "restart") && !deleted && status.rowsRead >= 1000 && status.status !== "done") { writeFileSync(path.join(run.scratch, "tautulli.json"), JSON.stringify({count,straddle:true,malformed:true,modernEpisodes:true,deleted:[1]}));deleted=true }
    if (mode === "restart" && !killed && status.rowsRead >= 1000 && status.status !== "done") { await restart(run, deadline); killed = true }
    return status.status === "done"
  })
  const wallSeconds = (performance.now() - before) / 1000, cpuSeconds = mode === "restart" ? null : cpu(run.app.pid) - cpuBefore, loadAfter = loadavg()
  assert.equal(status.rowsRead, count); assert.equal(status.imported, mode === "perf" ? count : 2398); assert.equal(status.skippedCutoff, mode === "perf" ? 0 : 100); assert.equal(status.siloOverlap, 2); assert.equal(status.skippedOverlap, mode === "perf" ? 0 : 1); assert.equal(status.skippedMalformed, mode === "perf" ? 0 : 1)
  if (mode === "restart") assert(killed)
  const allPlays = async () => {
    const plays = []
    let cursor
    do {
      const page = await api("GET", `/api/plays?short=show&limit=500${cursor ? `&before=${encodeURIComponent(cursor)}` : ""}`)
      plays.push(...page.items)
      cursor = page.nextCursor
    } while (cursor)
    return plays
  }
  const items = await allPlays()
  assert.equal(items.filter(p => p.source === "tautulli").length, status.imported)
  assert.equal(new Set(items.map(p => p.id)).size, items.length)
  for (let i = 1; i < items.length; i++) assert(items[i - 1].endedAt >= items[i].endedAt)
  assert.equal(items.filter(p => p.source === "silo").length, 2)
  if (mode !== "perf") assert.equal(items.filter(p => p.source === "recorder").length, 2)
  const importedItems = items.filter(p => p.source === "tautulli")
  if (mode !== "perf") {
    const owner = items.find(p => p.nativeId === "recorder-owner")
    const shared = items.find(p => p.nativeId === "recorder-proof")
    assert(importedItems.some(p => p.viewerId === owner.viewerId && p.viewerName === "Owner current" && p.completed === true))
    assert(importedItems.some(p => p.viewerId === shared.viewerId))
    assert(importedItems.some(p => p.nativeId === "tautulli:1001"))
  }
  let seriesProof = null, libraryProof = null
  if (mode !== "perf") {
    const modern = importedItems.find(p => p.nativeId === "tautulli:2")
    assert.equal(modern.tvdbId, 393189)
    assert.equal(modern.libraryId, "2")
    assert.equal(modern.libraryName, "TV Shows")
    const track = importedItems.find(p => p.nativeId === "tautulli:3")
    assert.equal(track.libraryId, null)
    assert.equal(track.libraryName, null)
    libraryProof = { fromPlex: modern, beforeRunAgain: track }
    const summary = (await api("GET", "/api/requests")).find(r => r.id === "tautulli-series").watch
    assert.equal(summary.watched, 2)
    const db = new DatabaseSync(path.join(run.scratch, "curatebrr.db"))
    const stored = db.prepare("SELECT native_id,tvdb_id,season_number,episode_number FROM watch_plays WHERE native_id='tautulli:2'").get()
    assert.equal(stored.tvdb_id, 393189)
    db.close()
    seriesProof = { stored, summary }
    const prior = new DatabaseSync(path.join(run.scratch, "curatebrr.db"))
    prior.exec("PRAGMA busy_timeout=5000; UPDATE watch_plays SET tvdb_id=NULL WHERE native_id='tautulli:2'")
    prior.close()
    assert.equal((await api("GET", "/api/requests")).find(r => r.id === "tautulli-series").watch.watched, 1)
  }
  let repeated = null, recovered = null
  if (mode !== "perf") {
    writeFileSync(path.join(run.scratch, "tautulli.json"), JSON.stringify({ count, straddle:true, modernEpisodes:true, reportSections:true, deleted: deleted ? [1] : [] }))
    await api("POST", endpoint)
    await until(async deadline => { repeated = await api("GET", endpoint, deadline); assert.notEqual(repeated.status,"error",repeated.error); return repeated.status === "done" })
    assert.equal(repeated.imported, 1)
    const retained = await allPlays()
    assert.equal(retained.filter(p=>p.source==="tautulli").length,2399)
    assert(retained.some(p=>p.nativeId==="tautulli:7"))
    const repaired = retained.find(p => p.nativeId === "tautulli:2")
    assert.equal(repaired.id, importedItems.find(p => p.nativeId === "tautulli:2").id)
    assert.equal(repaired.tvdbId, 393189)
    const track = retained.find(p => p.nativeId === "tautulli:3")
    assert.equal(track.id, libraryProof.beforeRunAgain.id)
    assert.equal(track.libraryId, "4")
    assert.equal(track.libraryName, "Music")
    libraryProof.afterRunAgain = track
    seriesProof.afterRunAgain = (await api("GET", "/api/requests")).find(r => r.id === "tautulli-series").watch
    assert.equal(seriesProof.afterRunAgain.watched, 2)
    recovered = repeated
    await api("POST", endpoint)
    await until(async deadline => { repeated = await api("GET", endpoint, deadline); assert.notEqual(repeated.status,"error",repeated.error); return repeated.status === "done" })
    assert.equal(repeated.imported, 0)
    const again = await allPlays()
    assert.equal(again.length, retained.length)
    assert.deepEqual(again.map(p=>p.id), retained.map(p=>p.id))
    const byNative=new Map(retained.map(p=>[p.nativeId,p]))
    for(const prior of items)assert.equal(byNative.get(prior.nativeId).id,prior.id)
  }

  const calls = requests(run)
  const began = Date.parse(status.beganAt), ended = began + wallSeconds * 1000
  const timed = calls.filter(r=>Date.parse(r.at)>=began && Date.parse(r.at)<=ended)
  const tautulli = timed.filter(r => r.path === "/tautulli/api/v2"), plex = timed.filter(r => r.path.startsWith("/plex-tautulli"))
  if (mode !== "perf") assert.equal(plex.filter(r => r.path === "/plex-tautulli/library/metadata/3000").length, 1)
  const allTautulli = calls.filter(r=>r.path==="/tautulli/api/v2")
  const max10s = Math.max(...allTautulli.map(r => allTautulli.filter(v => Date.parse(v.at) >= Date.parse(r.at) && Date.parse(v.at) < Date.parse(r.at) + 10000).length))
  assert(max10s <= 10); assert(tautulli.every(r => r.status === 200 && r.hasCredential)); assert(!calls.some(r => r.unexpected))
  assert(!readFileSync(run.app.log, "utf8").includes("fixture-tautulli-secret")); assert(!JSON.stringify(status).includes("fixture-tautulli-secret"))
  if (mode === "perf") assert(wallSeconds <= 300)
  writeFileSync(path.join(evidence, `${mode}.json`), JSON.stringify({ verdict: "VERIFIED", mode, revision: run.revision, dirty: run.dirty, instance: run.origin, evidence: run.evidence, status, recovered, repeated, seriesProof, libraryProof, apiPlayCount: items.length, wallSeconds, cpuSeconds, cores: cpus().length, loadBefore, loadAfter, cpuVerdict: loadBefore[0] > cpus().length || loadAfter[0] > cpus().length ? "INCONCLUSIVE" : "VERIFIED", tautulliCalls: tautulli.length, plexCalls: plex.length, tautulliRequestsPerSecond:tautulli.length/wallSeconds, plexRequestsPerSecond:plex.length/wallSeconds, maxTautulliRequestsIn10Seconds: max10s, tautulli, plex }, null, 2))
  console.log(JSON.stringify({ mode, status, wallSeconds, cpuSeconds, max10s }))
} finally { verify("stop") }
