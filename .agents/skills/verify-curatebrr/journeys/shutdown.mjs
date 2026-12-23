// SPDX-License-Identifier: GPL-2.0-or-later

import { execFileSync } from "node:child_process"
import { readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"

export default async function ({ api, appURL, page, assert, upstream, restart, until, wait }) {
  const { scratch } = JSON.parse(readFileSync(".evidence/verify/instance.json", "utf8"))
  const helper = join(scratch, "shutdown.test")
  execFileSync("go", ["test", "-c", "-o", helper, ".agents/skills/verify-curatebrr/journeys/shutdown_test.go"])
  const movie = "/server/library/Movies/Shutdown"
  const retry = "/server/library/TV Shows/Andor/Season 01"
  const state = () => JSON.parse(execFileSync("sqlite3", [
    "-readonly", "-json", "-cmd", ".timeout 5000", join(scratch, "curatebrr.db"),
    `SELECT
      (SELECT count(*) FROM refresh_pending WHERE folder='${movie}') AS pending,
      EXISTS(SELECT 1 FROM refresh_held WHERE folder='${retry}' AND retry) AS held,
      (SELECT sent_at FROM refresh_retry_receipts WHERE folder='${retry}') AS retry,
      (SELECT json_extract(record,'$.FirstSentAt') FROM refresh_confirmations WHERE folder='${movie}' AND server_id=c.id) AS plex,
      (SELECT json_extract(record,'$.FirstSentAt') FROM refresh_confirmations WHERE folder='${movie}' AND server_id=s.id) AS silo,
      p.last_seen_at AS seen, p.started_at AS started, p.watched_seconds AS watched, p.last_state AS state
    FROM connections c CROSS JOIN connections s LEFT JOIN plex_streams p ON p.connection_id=c.id AND p.session_id='shutdown'
    WHERE c.name='Plex Video' AND s.name='Silo'`,
  ], { encoding: "utf8" }))[0]
  const plex = "/plex-video/library/sections/movies/refresh"
  const silo = "/silo/api/v2/scan"
  const session = {
    ratingKey: "42", sessionKey: "1", type: "movie", title: "Shutdown", librarySectionID: "movies",
    duration: 300000, viewOffset: 45000, User: { id: 42, title: "Viewer" },
    Session: { id: "shutdown" }, Player: { state: "playing" },
  }
  const playing = { MediaContainer: { size: 1, Metadata: [session] } }
  upstream.route("GET /plex-video/status/sessions", 200, playing)
  upstream.route("GET /plex-video/library/metadata/42", 200, playing)
  upstream.route("GET /plex-video/", 200, { MediaContainer: { version: "1.0", machineIdentifier: "verify-video-machine" } })
  upstream.route("GET " + plex, 200, {})
  await until(() => state().state === "playing", "Plex session not recorded")
  const title = { id: 9191, tmdbId: 88991, title: "Shutdown", path: movie, hasFile: true,
    movieFile: { id: 1291, path: movie + "/movie.mkv", size: 500 } }
  upstream.route("GET /radarr/api/v3/movie", 200, [title])
  upstream.route("GET /radarr/api/v3/movie/9191", 200, title)
  upstream.route("GET /radarr/api/v3/history/since", 200, [{
    id: 95991, movieId: title.id, movie: title, date: new Date().toISOString(),
    eventType: "downloadFolderImported", data: { importedPath: title.movieFile.path },
  }])
  const routes = join(scratch, "routes.json")
  const overrides = JSON.parse(readFileSync(routes, "utf8"))
  writeFileSync(routes, JSON.stringify({ ...overrides, ["POST " + silo]: { status: 202, body: {}, delayMs: 20000 } }))
  const arr = (await api("GET", "/api/connections")).json.find(c => c.name === "Radarr")
  const response = await fetch(appURL + "/webhooks/arr/" + arr.id, {
    method: "POST", headers: { Authorization: "Basic " + Buffer.from("fixture-webhook-user:fixture-webhook-password").toString("base64") },
    body: JSON.stringify({ eventType: "Download" }),
  })
  assert.equal(response.status, 204)
  const attempts = () => upstream.requests().filter(r => r.path === plex || r.path === silo)
    .map(r => r.path === plex ? "plex " + new URLSearchParams(r.query).get("path") : "silo " + JSON.parse(r.body).path).sort()
  await until(() => attempts().includes("silo " + movie) && state().plex, "waiting for Plex receipt and outstanding Silo response")
  execFileSync(helper, [], { env: { ...process.env, CURATEBRR_SHUTDOWN_FIXTURE: scratch }, stdio: "inherit" })
  const before = state()
  console.log("Before shutdown", before, attempts())
  assert.equal(before.pending, 1)
  assert.equal(before.held, 1)
  assert.equal(before.retry, null)
  assert.equal(before.silo, null)
  assert.equal(before.state, "playing")
  assert.equal(before.watched, 0)
  assert.deepEqual(attempts(), ["plex " + movie, "silo " + movie])
  writeFileSync(routes, JSON.stringify(overrides))
  let previous = before
  for (let i = 1; i <= 2; i++) {
    await page.evaluate(async url => {
      const response = await fetch(url)
      if (response.headers.get("content-type") !== "text/event-stream") throw Error("no event stream")
      const reader = response.body.getReader()
      if ((await reader.read()).done) throw Error("stream already ended")
      window.streamClosed = (async () => {
        while (!(await reader.read()).done) {}
        return true
      })()
    }, appURL + "/api/events")
    const start = Date.now()
    await restart()
    const elapsed = Date.now() - start
    assert.ok(elapsed < 10000, "restart waited for the delayed reply")
    await page.waitForFunction(() => window.streamClosed)
    await until(() => {
      const now = state()
      return !now.pending && !now.held && now.retry && now.silo && now.seen > previous.seen
    }, "owed deliveries and new playback observation")
    await wait(1000)
    const after = state()
    console.log("Restart", i, elapsed, "ms", after, attempts())
    assert.equal(after.pending, 0)
    assert.equal(after.held, 0)
    assert.equal(after.plex, before.plex)
    assert.equal(after.started, before.started)
    assert.equal(after.state, "playing")
    assert.equal(after.watched, 0)
    if (i === 2) assert.deepEqual([after.silo, after.retry], [previous.silo, previous.retry])
    assert.deepEqual(attempts(), ["plex " + movie, "silo " + movie, "silo " + movie, "silo " + retry].sort())
    previous = after
  }
  assert.doesNotMatch(readFileSync(join(scratch, "app.log"), "utf8"), /database is closed|panic:|Application stopped/)
}
