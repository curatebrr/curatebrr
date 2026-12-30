// A confirmed title shows Unknown once Check now finds its file on neither the
// media servers nor the arr. Its event log keeps Confirmed and nothing is refreshed.
// Precondition: `verify.mjs fixture digest-native-links` before driving.
export default async function ({ page, capture, navigate, api, upstream, assert, until }) {
  const title = "Existing movie"
  const folder = "/server/library/Movies/Existing"
  const file = `${folder}/current.mkv`
  const other = "/server/library/Movies/Other/other.mkv"
  const { settings, version } = (await api("GET", "/api/groups")).json
  settings.groups.refreshes.options.comparison = true
  assert.equal(settings.groups.refreshes.options.reportOnly, false, "Refreshes run normally")
  assert.equal((await api("PUT", "/api/groups", { settings, version })).status, 200)

  const arr = listed => {
    const movie = { id: 9001, tmdbId: 70001, title, path: folder, hasFile: listed }
    if (listed) movie.movieFile = { path: file, size: 42 }
    upstream.route("GET /radarr/api/v3/movie", 200, [
      movie,
      { id: 9002, tmdbId: 70002, title: "Other movie", path: "/server/library/Movies/Other", hasFile: true, movieFile: { path: other, size: 7 } },
    ])
  }
  const catalogs = (status, ...files) => {
    const items = files.map(name => ({ id: name === file ? "70001" : "70002", name, size: name === file ? 42 : 7 }))
    upstream.route("GET /silo/api/v2/catalog", status, { items: items.map(({ id }) => ({ content_id: `movie-tmdb-${id}` })), page: { has_more: false } })
    for (const { id, name, size } of items)
      upstream.route(`GET /silo/api/v2/catalog/items/movie-tmdb-${id}`, 200, {
        content_id: `movie-tmdb-${id}`,
        type: "movie",
        tmdb_id: id,
        versions: [{ file_path: name, file_size: size }],
      })
    const Metadata = items.map(({ id, name, size }) => ({
      ratingKey: `verify-${id}`,
      type: "movie",
      guid: `plex://movie/verify-${id}`,
      Guid: [{ id: `tmdb://${id}` }],
      Media: [{ Part: [{ file: name, size }] }],
    }))
    upstream.route("GET /plex-video/library/sections/movies/all", status, {
      MediaContainer: { size: Metadata.length, totalSize: Metadata.length, offset: 0, Metadata },
    })
  }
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
  const rows = async () => (await api("GET", "/api/ui/activity")).json.items.filter(item => item.title === title)
  const shows = async (state, message) => {
    await until(async () => {
      const found = await rows()
      return found.length === 2 && found.every(row => row.state === state)
    }, message)
    await navigate("Activity")
    const badges = page.locator(".activityrow").filter({ hasText: title }).locator(".badge")
    await until(async () => {
      const found = await badges.allTextContents()
      return found.length > 0 && found.every(text => text === state)
    }, `${message} on the page`)
  }

  await page.setViewportSize({ width: 1440, height: 900 })
  arr(true)
  catalogs(200, file, other)
  await checkNow()
  await shows("Confirmed", "Silo and Plex Video start Confirmed")
  await capture("confirmed-1440", "Existing movie is Confirmed on both servers")

  arr(false)
  for (const [message, status] of [["An outage", 503], ["An empty catalog", 200]]) {
    catalogs(status)
    await checkNow()
    assert.deepEqual((await rows()).map(row => row.state), ["Confirmed", "Confirmed"], `${message} does not prove the file is gone`)
  }

  catalogs(200, other)
  await checkNow()
  await shows("Unknown", "Activity stops showing Confirmed")
  await page.reload({ waitUntil: "domcontentloaded" })
  await shows("Unknown", "A reload keeps Unknown")
  await capture("gone-1440", "Existing movie is Unknown on both servers")
  for (const row of await rows()) {
    const { events } = (await api("GET", `/api/activity/${row.id}/events`)).json
    assert.ok(events.some(event => event.state === "Confirmed"), `${row.server} log keeps Confirmed`)
  }
  await page.getByRole("button", { name: `Show 2 events for ${title}`, exact: true }).click()
  await page.getByRole("button", { name: `Event log for ${title}, Silo, event`, exact: false }).click()
  const log = page.getByRole("dialog", { name: "Event log", exact: true })
  await log.getByText("Confirmed", { exact: true }).first().waitFor()
  await capture("event-log-1440", "The event log keeps the earlier Confirmed", log)
  await page.keyboard.press("Escape")
  await log.waitFor({ state: "hidden" })
  assert.deepEqual((await api("GET", "/api/mismatches")).json.items.filter(item => item.title === title), [], "A file gone from both sides is not a mismatch")
  await page.setViewportSize({ width: 390, height: 844 })
  await capture("gone-390", "Unknown on a phone", page.locator(".activityrow").filter({ hasText: title }).first())
  await page.setViewportSize({ width: 1440, height: 900 })

  arr(true)
  catalogs(200, file, other)
  await checkNow()
  await shows("Confirmed", "A file both sides list again is Confirmed")
  await capture("returned-1440", "Existing movie is Confirmed again")

  const sent = upstream.requests().filter(r => r.path.endsWith("/scan") || r.path.endsWith("/refresh"))
  assert.deepEqual(sent, [], "No comparison sends a refresh")
}
