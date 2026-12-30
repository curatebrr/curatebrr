// A refreshed title still missing after its last pass stays in Mismatches until
// Check now finds its file. The miss stays in the event log and nothing is refreshed.
// Precondition: `verify.mjs fixture missed-refresh` before driving.
export default async function ({ page, capture, navigate, api, upstream, assert, until }) {
  const title = "Existing movie"
  const folder = "/server/library/Movies/Existing"
  const file = `${folder}/current.mkv`
  const { settings, version } = (await api("GET", "/api/groups")).json
  settings.groups.refreshes.options.comparison = true
  assert.equal(settings.groups.refreshes.options.reportOnly, false, "Refreshes run normally")
  assert.equal((await api("PUT", "/api/groups", { settings, version })).status, 200)
  upstream.route("GET /radarr/api/v3/movie", 200, [
    { id: 9001, tmdbId: 70001, title, path: folder, hasFile: true, movieFile: { path: file, size: 42 } },
  ])
  const catalog = (status, size) => {
    const listed = size !== undefined
    upstream.route("GET /silo/api/v2/catalog", status, { items: listed ? [{ content_id: "movie-tmdb-70001" }] : [], page: { has_more: false } })
    upstream.route("GET /silo/api/v2/catalog/items/movie-tmdb-70001", 200, {
      content_id: "movie-tmdb-70001",
      type: "movie",
      tmdb_id: "70001",
      versions: [{ file_path: file, file_size: size }],
    })
    const Metadata = listed
      ? [{ ratingKey: "verify-video-key", type: "movie", guid: "plex://movie/verify-video", Guid: [{ id: "tmdb://70001" }], Media: [{ Part: [{ file, size }] }] }]
      : []
    upstream.route("GET /plex-video/library/sections/movies/all", status, {
      MediaContainer: { size: Metadata.length, totalSize: Metadata.length, offset: 0, Metadata },
    })
  }
  const mismatches = async () => (await api("GET", "/api/mismatches")).json.items.filter(item => item.title === title)
  const reads = () =>
    ["/silo/api/v2/catalog", "/plex-video/library/sections/movies/all"].map(
      path => upstream.requests().filter(r => r.path === path).length
    )
  const readAfter = async start => {
    const before = reads()
    await start()
    await until(() => reads().every((count, i) => count > before[i]), "Both catalogs were read")
  }
  // One comparison can already be running and another starts only when it ends, so a
  // third round of reads proves that the comparison requested here has finished.
  const checkNow = async () => {
    await navigate("Mismatches")
    const response = page.waitForResponse(r => new URL(r.url()).pathname === "/api/compare" && r.request().method() === "POST")
    await readAfter(async () => {
      await page.getByRole("button", { name: "Check now", exact: true }).click()
      assert.equal((await response).status(), 202)
    })
    for (let round = 2; round <= 3; round++) await readAfter(async () => assert.equal((await api("POST", "/api/compare")).status, 202))
  }

  await page.setViewportSize({ width: 1440, height: 900 })
  await navigate("Mismatches")
  await page.locator(".mismatch").filter({ hasText: title }).first().waitFor()
  await capture("mismatches-1440", "Existing movie is listed for Silo and Plex Video")
  const missed = await mismatches()
  assert.equal(missed.length, 2)
  for (const [name, status, size] of [["An outage", 503], ["A catalog without the file", 200], ["Another size", 200, 41]]) {
    catalog(status, size)
    await checkNow()
    assert.deepEqual((await mismatches()).map(item => item.id).sort(), missed.map(item => item.id).sort(), `${name} clears nothing`)
  }

  catalog(200, 42)
  await checkNow()
  await until(async () => (await mismatches()).length === 0, "The found file clears both mismatches")
  await page.reload({ waitUntil: "domcontentloaded" })
  await page.getByRole("heading", { name: "Mismatches", exact: true }).waitFor()
  await page.getByText("Loading...", { exact: true }).waitFor({ state: "hidden" })
  assert.equal(await page.locator(".mismatch").filter({ hasText: title }).count(), 0)
  await capture("cleared-1440", "Existing movie has left Mismatches")

  const rows = (await api("GET", "/api/ui/activity")).json.items.filter(item => item.title === title)
  assert.deepEqual(rows.map(row => row.state), ["Confirmed", "Confirmed"])
  for (const row of rows) {
    const { events } = (await api("GET", `/api/activity/${row.id}/events`)).json
    for (const state of ["Refresh sent", "Mismatch", "Confirmed"]) assert.ok(events.some(event => event.state === state), `${row.server} log has ${state}`)
  }
  await navigate("Activity")
  const activity = page.locator(".activityrow").filter({ hasText: title })
  await activity.first().waitFor()
  await capture("activity-1440", "Activity shows Confirmed")
  await page.getByRole("button", { name: `Show 2 events for ${title}`, exact: true }).click()
  await page.getByRole("button", { name: `Event log for ${title}, Silo, event`, exact: false }).click()
  const log = page.getByRole("dialog", { name: "Event log", exact: true })
  await log.getByText("Mismatch", { exact: true }).first().waitFor()
  await capture("event-log-1440", "The event log keeps the miss before Confirmed", log)
  await page.keyboard.press("Escape")
  await page.setViewportSize({ width: 390, height: 844 })
  await capture("activity-390", "Activity on a phone")

  const sent = upstream.requests().filter(r => r.path.endsWith("/scan") || r.path.endsWith("/refresh"))
  assert.deepEqual(sent, [], "No comparison sends a refresh")
}
