// A media server or arr that answers but lists no files proves nothing. Statuses
// stay, no refresh is sent, and Mismatches names the list. A normal answer
// clears the notice and still repairs a real difference.
// Precondition: `start --quiet-period 5s`, then `verify.mjs fixture digest-native-links`.
export default async function ({ page, capture, navigate, api, upstream, assert, until, wait }) {
  const title = "Existing movie"
  const root = "/server/library/Movies"
  const movies = {
    70001: { title, folder: `${root}/Existing`, file: "current.mkv", size: 42 },
    70002: { title: "Other movie", folder: `${root}/Other`, file: "other.mkv", size: 7 },
    70003: { title: "New movie", folder: `${root}/New`, file: "new.mkv", size: 9 },
  }
  const { settings, version } = (await api("GET", "/api/groups")).json
  settings.groups.refreshes.options.comparison = true
  assert.equal(settings.groups.refreshes.options.reportOnly, false, "Refreshes run normally")
  assert.equal((await api("PUT", "/api/groups", { settings, version })).status, 200)

  const arr = (ids, withFiles = true) =>
    upstream.route(
      "GET /radarr/api/v3/movie",
      200,
      ids.map(id => {
        const { title, folder, file, size } = movies[id]
        const movie = { id: Number(id) - 61000, tmdbId: Number(id), title, path: folder, hasFile: withFiles }
        return withFiles ? { ...movie, movieFile: { path: `${folder}/${file}`, size } } : movie
      })
    )
  const servers = ids => {
    upstream.route("GET /silo/api/v2/catalog", 200, {
      items: ids.map(id => ({ content_id: `movie-tmdb-${id}` })),
      page: { has_more: false },
    })
    const Metadata = ids.map(id => {
      const { folder, file, size } = movies[id]
      const name = `${folder}/${file}`
      upstream.route(`GET /silo/api/v2/catalog/items/movie-tmdb-${id}`, 200, {
        content_id: `movie-tmdb-${id}`,
        type: "movie",
        tmdb_id: String(id),
        versions: [{ file_path: name, file_size: size }],
      })
      return {
        ratingKey: `verify-${id}`,
        type: "movie",
        guid: `plex://movie/verify-${id}`,
        Guid: [{ id: `tmdb://${id}` }],
        Media: [{ Part: [{ file: name, size }] }],
      }
    })
    upstream.route("GET /plex-video/library/sections/movies/all", 200, {
      MediaContainer: { size: Metadata.length, totalSize: Metadata.length, offset: 0, Metadata },
    })
  }
  upstream.route("GET /plex-video/library/sections/movies/refresh", 200, {})
  const reads = () =>
    ["/silo/api/v2/catalog", "/plex-video/library/sections/movies/all"].map(
      path => upstream.requests().filter(r => r.path === path).length
    )
  const readAfter = async start => {
    const before = reads()
    await start()
    await until(() => reads().every((count, i) => count > before[i]), "Both catalogs were read")
  }
  // See confirmed-gone: a third round of reads proves that this comparison finished.
  const checkNow = async () => {
    await navigate("Mismatches")
    await readAfter(() => page.getByRole("button", { name: "Check now", exact: true }).click())
    for (let round = 2; round <= 3; round++)
      await readAfter(async () => assert.equal((await api("POST", "/api/compare")).status, 202))
  }
  const sent = () => upstream.requests().filter(r => r.path.endsWith("/scan") || r.path.endsWith("/refresh"))
  const statuses = async () =>
    (await api("GET", "/api/ui/activity")).json.items.filter(item => item.title === title).map(item => item.state)
  const notice = page.locator(".notice").filter({ hasText: "listed no files at the last check" })
  const unanswered = async () => {
    const { items, unanswered } = (await api("GET", "/api/mismatches")).json
    assert.deepEqual(
      items.filter(item => item.title === title || item.title === "Other movie"),
      [],
      "No new mismatch"
    )
    return unanswered
      .map(({ name, library }) => (library === undefined ? name : `${library || "Unnamed library"} on ${name}`))
      .sort()
  }
  const provesNothing = async (what, expected) => {
    await checkNow()
    // Longer than the quiet period and a dispatcher tick, so queued work would show.
    await wait(12_000)
    assert.deepEqual(sent(), [], `${what} sends no refresh`)
    assert.deepEqual(await statuses(), ["Confirmed", "Confirmed"], `${what} keeps both confirmations`)
    assert.deepEqual(await unanswered(), expected, `${what} is named`)
    await notice.waitFor()
    assert.match(await notice.textContent(), /queued no refreshes/)
  }

  await page.setViewportSize({ width: 1440, height: 900 })
  arr([70001, 70002])
  servers([70001, 70002])
  await checkNow()
  await until(async () => (await statuses()).join() === "Confirmed,Confirmed", "Silo and Plex Video start Confirmed")
  assert.deepEqual(await unanswered(), [], "Lists with files need no notice")
  assert.equal(await notice.count(), 0)

  servers([])
  const names = ["Movies on Silo", "Unnamed library on Plex Video"]
  await provesNothing("An empty library", names)
  await capture("library-1440", "Both media servers listed no movies")
  await page.setViewportSize({ width: 768, height: 1024 })
  await capture("library-768", "The notice on a tablet")
  await page.setViewportSize({ width: 390, height: 844 })
  await capture("library-390", "The notice on a phone")
  await page.setViewportSize({ width: 1440, height: 900 })
  await navigate("Activity")
  await capture("activity-1440", "Existing movie is still Confirmed")

  servers([70001, 70002])
  arr([])
  await provesNothing("An empty arr", ["Radarr"])
  await capture("arr-1440", "Radarr listed no titles")
  arr([70001, 70002], false)
  await provesNothing("An arr without files", ["Radarr"])

  arr([70001, 70002, 70003])
  await checkNow()
  await until(() => sent().length >= 2, "A normal answer still refreshes the missing movie", 60_000)
  await wait(12_000)
  assert.ok(
    sent().every(r => decodeURIComponent(`${r.query}${r.body}`).includes(movies[70003].folder)),
    `Only New movie is refreshed: ${JSON.stringify(sent())}`
  )
  assert.deepEqual(await unanswered(), [], "The notice clears")
  await navigate("Mismatches")
  await until(async () => (await notice.count()) === 0, "The notice leaves the page")
  await capture("normal-1440", "Every list has files again")
}
