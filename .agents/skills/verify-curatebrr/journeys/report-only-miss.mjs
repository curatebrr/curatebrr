// Report only: a confirmed file that disappears becomes a mismatch, the earlier
// confirmation stays in the event log, and nothing is refreshed.
// Precondition: `verify.mjs fixture digest-native-links` before driving.
export default async function ({ page, capture, navigate, api, upstream, assert, until }) {
  const title = "Existing movie"
  const file = "/server/library/Movies/Existing/current.mkv"
  const { settings, version, kinds } = (await api("GET", "/api/groups")).json
  settings.groups.refreshes.options.comparison = settings.groups.refreshes.options.reportOnly = true
  assert.equal((await api("PUT", "/api/groups", { settings, version })).status, 200, "Report only is saved")

  const movies = (await api("GET", "/api/connections")).json.find(c => c.name === "Radarr")
  assert.equal(kinds[movies.id], "radarr")
  upstream.route("GET /radarr/api/v3/movie", 200, [
    { id: 9001, tmdbId: 70001, title, path: "/server/library/Movies/Existing", hasFile: true, movieFile: { path: file, size: 42 } },
  ])
  const catalogs = {
    outage: () => {
      upstream.route("GET /silo/api/v2/catalog", 503, {})
      upstream.route("GET /plex-video/library/sections/movies/all", 503, {})
    },
    missing: () => {
      upstream.route("GET /silo/api/v2/catalog", 200, { items: [], page: { has_more: false } })
      upstream.route("GET /plex-video/library/sections/movies/all", 200, {
        MediaContainer: { size: 0, totalSize: 0, offset: 0, Metadata: [] },
      })
    },
    present: () => {
      upstream.route("GET /silo/api/v2/catalog", 200, { items: [{ content_id: "movie-tmdb-70001" }], page: { has_more: false } })
      upstream.route("GET /silo/api/v2/catalog/items/movie-tmdb-70001", 200, {
        content_id: "movie-tmdb-70001",
        type: "movie",
        tmdb_id: "70001",
        versions: [{ file_path: file, file_size: 42 }],
      })
      upstream.route("GET /plex-video/library/sections/movies/all", 200, {
        MediaContainer: {
          size: 1,
          totalSize: 1,
          offset: 0,
          Metadata: [{ ratingKey: "verify-video-key", type: "movie", guid: "plex://movie/verify-video", Guid: [{ id: "tmdb://70001" }], Media: [{ Part: [{ file, size: 42 }] }] }],
        },
      })
    },
  }
  const reads = () =>
    ["/silo/api/v2/catalog", "/plex-video/library/sections/movies/all"].map(
      path => upstream.requests().filter(r => r.path === path).length
    )
  const checkNow = async catalog => {
    catalogs[catalog]()
    const before = reads()
    await navigate("Mismatches")
    const button = page.getByRole("button", { name: "Check now", exact: true })
    const response = page.waitForResponse(r => new URL(r.url()).pathname === "/api/compare" && r.request().method() === "POST")
    await button.click()
    assert.equal((await response).status(), 202)
    await until(() => reads().every((count, i) => count > before[i]), `${catalog}: both catalogs were read`)
  }
  const mismatches = async () => (await api("GET", "/api/mismatches")).json.items.filter(item => item.title === title)
  // Activity groups rows whose state matches, so the API supplies each server's state.
  const shows = async (state, message) => {
    await until(async () => {
      const rows = (await api("GET", "/api/ui/activity")).json.items.filter(item => item.title === title)
      return rows.length === 2 && rows.every(row => row.state === state)
    }, message)
    await navigate("Activity")
    const badges = page.locator(".activityrow").filter({ hasText: title }).locator(".badge")
    await until(async () => {
      const found = await badges.allTextContents()
      return found.length > 0 && found.every(text => text === state)
    }, `${message} on the page`)
  }

  await page.setViewportSize({ width: 1440, height: 900 })
  await checkNow("present")
  await shows("Confirmed", "Silo and Plex start Confirmed")
  await capture("confirmed-1440", "Existing movie is Confirmed on both servers")

  await checkNow("outage")
  await page.waitForTimeout(1500)
  assert.deepEqual(await mismatches(), [], "An unreadable catalog is not a miss")
  await shows("Confirmed", "An outage leaves the confirmation in place")

  await checkNow("missing")
  await until(async () => (await mismatches()).length === 2, "Both servers list the miss")
  await page.reload({ waitUntil: "domcontentloaded" })
  await page.locator(".mismatch").filter({ hasText: title }).first().waitFor()
  await capture("mismatches-1440", "Existing movie is listed for Silo and Plex Video")
  await page.locator(".mismatch").filter({ hasText: title }).first().getByRole("button", { name: "Event log" }).click()
  const log = page.getByRole("dialog", { name: "Event log", exact: true })
  await log.getByText("Confirmed", { exact: true }).first().waitFor()
  const text = await log.innerText()
  assert.match(text, /Mismatch/)
  assert.match(text, /Confirmed/, "The earlier confirmation stays in the event log")
  await capture("event-log-1440", "The event log keeps Confirmed before Mismatch", log)
  await page.keyboard.press("Escape")
  await log.waitFor({ state: "hidden" })
  await shows("Mismatch", "Activity no longer shows Confirmed")
  await capture("activity-mismatch-1440", "Activity shows Mismatch on both servers")
  await page.setViewportSize({ width: 390, height: 844 })
  await navigate("Mismatches")
  await page.locator(".mismatch").filter({ hasText: title }).first().waitFor()
  await capture("mismatches-390", "The same misses on a phone")
  await page.setViewportSize({ width: 1440, height: 900 })

  await checkNow("present")
  await until(async () => (await mismatches()).length === 0, "The returned file clears the mismatch")
  await shows("Confirmed", "A matching comparison returns the title to Confirmed")
  await capture("confirmed-again-1440", "Existing movie is Confirmed again")

  // Discord gets one summary per server after its first comparison, with or without Report only.
  const summary = r => r.path.startsWith("/discord/") && r.body.includes("First-run summary")
  const writes = upstream.requests().filter(r => (r.method !== "GET" || r.path.endsWith("/refresh")) && !summary(r))
  assert.deepEqual(writes, [], "Report only sends no refresh")
}
