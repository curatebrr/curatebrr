// SPDX-License-Identifier: GPL-2.0-or-later

import { editGroups, saveGroups, selectGroups } from "./settings.mjs"
import { execFileSync } from "node:child_process"
import { readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"

export default async function ({ api, appURL, navigate, assert, upstream, until, restart, capture, page }) {
  await navigate("Connections")
  await page.getByText("Radarr", { exact: true }).first().waitFor()
  await capture("connections-before", "Owner can open Connections before making any choice")
  const { scratch } = JSON.parse(readFileSync(".evidence/verify/instance.json", "utf8"))
  const writer = join(scratch, "fixture.test")
  execFileSync("go", ["test", "-c", "-o", writer, "./web/e2e"], { env: { ...process.env, CGO_ENABLED: "0" } })
  const fixture = (mode, folder) => execFileSync(writer, ["-test.run=^TestUIFixture$"], {
    env: { ...process.env, CURATEBRR_UI_FIXTURE: JSON.stringify({ directory: scratch, upstream: upstream.origin, mode, folder }) },
  })
  const choose = async mask => {
    const dialog=await editGroups(page)
    await selectGroups(dialog,mask)
    await saveGroups(page,dialog)
  }
  const read = path => api("GET", "/api/" + path)
  const settings = (await read("groups")).json
  assert.equal(settings.chosen,true)
  for(const g of Object.values(settings.settings.groups)) {
    for(const key of Object.keys(g.options))g.options[key]=false
  }
  for(const [id,uses] of Object.entries(settings.settings.connections)){
    const kind=settings.kinds[id]
    Object.assign(uses,{requests:kind==="radarr", playback:kind==="silo", refreshes:["radarr","silo"].includes(kind), recentlyAdded:false})
  }
  const mixed=await api("PUT","/api/groups",{version:settings.version,settings:settings.settings})
  assert.equal(mixed.status,200)
  await page.reload()
  await page.getByRole("button",{name:"Manage groups"}).waitFor()
  const connections = (await read("connections")).json
  const silo = connections.find(c => c.kind === "silo")
  const excluded = connections.find(c => c.kind === "plex")
  const start = upstream.requests().length
  for (const mask of [0, 1, 2, 3, 4, 5, 6, 7]) {
    await choose(mask)
    assert.equal((await read("groups")).json.chosen, true)
    const check = async (path, enabled) => {
      const response = await read(path)
      assert.equal(response.status, enabled ? 200 : 404, mask + " " + path + " " + response.text.slice(0, 80))
      return response.json
    }
    await check("connections", true)
    await check("requests", mask & 1)
    await check("streams", mask & 2)
    await check("ui/activity", mask & 4)
    for (const path of ["discover", "requests/tags", "requests/rules", "requests/approvals", "plays", "stats/watch", "mismatches", "recently-added"]) {
      await check(path, false)
    }
    if (mask & 6) {
      const { items } = await check("servers", true)
      assert.deepEqual(items.map(c => c.id), [silo.id])
    }
    assert.equal((await api("POST", "/api/compare")).status, 404)
    assert.equal((await api("POST", "/api/servers/" + excluded.id + "/send-held")).status, 404)
    console.log("Requests, Playback, Refreshes mask", mask, "passed")
  }
  assert.ok(!upstream.requests().slice(start).some(r => /^\/(plex-down|discord|lidarr|sonarr)\//.test(r.path)))

  const film = { tmdbId: 81011, title: "New Snow", year: 2024 }
  const added = { ...film, id: 9041, path: "/server/library/Movies/New Snow", monitored: true, hasFile: false }
  const folder = "/server/library/Movies/New Snow"
  const scan = "/silo/api/v2/scan"
  const movie = "/radarr/api/v3/movie"
  const sessions = "/silo/api/v2/admin/sessions"
  const callCount = (path, method = "POST") => upstream.requests().slice(before).filter(r => r.path === path && r.method === method).length
  const before = upstream.requests().length
  const routes = join(scratch, "routes.json")
  const session = { session_id: "gap", profile_id: "gap", user_id: "gap", username: "Gap viewer", media_item_id: "movie-tmdb-81011", media_type: "movie", media_title: film.title }
  writeFileSync(routes, JSON.stringify({
    ["GET " + movie + "/lookup"]: { status: 200, body: [film] },
    ["GET " + movie]: { status: 200, body: [] },
    ["POST " + movie]: { status: 201, body: added, delayMs: 3000 },
    ["POST " + scan]: { status: 202, body: {}, delayMs: 3000 },
    ["GET " + sessions]: { status: 200, body: { items: [session], page: { has_more: false } }, delayMs: 3000 },
  }))
  fixture("quiet-held", folder)
  const input = { tmdbId: film.tmdbId, connectionId: connections.find(c => c.kind === "radarr").id, qualityProfileId: 4, rootFolderPath: "/radarr" }
  // The poller can reuse its last sample. Wait for a fresh poll before starting the writes.
  const live = read("streams")
  await until(() => callCount(sessions, "GET"), "Silo received the sessions poll")
  const began = Date.parse(upstream.requests().slice(before).find(r => r.path === sessions).at)
  const dispatch = api("POST", "/api/servers/" + silo.id + "/send-held")
  const submit = api("POST", "/api/requests", input)
  await until(() => callCount(scan) && callCount(movie), "All three calls reached their destinations")
  await choose(0)
  assert.ok(Date.now() - began < 3000, "All upstream replies must still be pending when saving")
  const late = { id: 9042, title: "Late arrival", tmdbId: 81012, path: "/server/library/Movies/Late arrival", hasFile: true }
  late.movieFile = { id: 123, path: late.path + "/movie.mkv", size: 123 }
  const gap = { id: 99001, movieId: late.id, movie: late, date: new Date().toISOString(),
    eventType: "downloadFolderImported", data: { importedPath: late.movieFile.path } }
  const nudge = async () => {
    const response = await fetch(appURL + "/webhooks/arr/" + input.connectionId, {
      method: "POST",
      headers: { Authorization: "Basic " + Buffer.from("fixture-webhook-user:fixture-webhook-password").toString("base64") },
      body: JSON.stringify({ eventType: "Download" }),
    })
    assert.equal(response.status, 204)
  }
  await nudge()
  for (const path of ["requests", "streams", "ui/activity"]) assert.equal((await read(path)).status, 404)
  const [sent, accepted] = await Promise.all([dispatch, submit, live])
  assert.equal(sent.status, 202, sent.text)
  assert.ok(accepted.status >= 200 && accepted.status < 300, accepted.text)
  const history = "/radarr/api/v3/history/since"
  assert.equal(callCount(history, "GET"), 0)
  upstream.clearRoutes()
  upstream.route("GET " + movie, 200, [added, late])
  upstream.route("GET " + history, 200, [gap])
  upstream.route("GET " + movie + "/" + late.id, 200, late)
  await choose(7)
  await nudge()
  await until(() => callCount(movie + "/" + late.id, "GET") > 0, "Poll read the late import")
  await until(() => {
    try { fixture("runtime-history", late.path); return true } catch { return false }
  }, "Late import updated inventory without queueing")
  assert.equal((await read("servers")).json.items.find(c => c.id === silo.id).readyCount, 0)
  assert.doesNotMatch((await read("streams")).text, /Gap viewer/)
  assert.match((await read("requests")).text, /New Snow/)
  const polls = callCount(history, "GET")
  await restart()
  assert.equal((await read("groups")).json.chosen, true)
  assert.match((await read("requests")).text, /New Snow/)
  assert.equal((await read("servers")).json.items.find(c => c.id === silo.id).readyCount, 0)
  await until(() => callCount(history, "GET") > polls, "Restart polled the overlap again")
  fixture("runtime-history", late.path)
  assert.equal(callCount(movie + "/" + late.id, "GET"), 1)
  assert.equal(callCount(scan), 1)
  assert.equal(callCount(movie), 1)
  console.log("Switched off during Radarr add, Silo scan and Silo playback. One add, one scan, no stale session across restart.")
}
