// SPDX-License-Identifier: GPL-2.0-or-later

const movie = { tmdbId: 81001, title: "Northbound", year: 2024 }
const sequel = { tmdbId: 81002, title: "Northbound II", year: 2025 }
const unknown = { tmdbId: 81003, title: "Northbound Short", year: 2026 }
const collection = { id: 81000, name: "Northbound Collection" }
const series = {
  tvdbId: 82001, title: "Northbound Express", year: 2025, seriesType: "standard", genres: ["Anime"],
  seasons: [0, 1, 2].map(seasonNumber => ({ seasonNumber, monitored: false })),
}
const cinema = "/radarr-cinema/api/v3"
const anime = "/sonarr-anime/api/v3"
const profiles = [{ id: 4, name: "HD" }, { id: 9, name: "Ultra HD" }]

function stubCatalog(upstream) {
  const get = (path, body) => upstream.route(`GET ${path}`, 200, body)
  for (const path of ["/radarr/api/v3", cinema]) {
    get(`${path}/movie`, [])
    get(`${path}/movie/lookup`, [movie, sequel, unknown])
  }
  for (const path of ["/sonarr/api/v3", anime]) {
    get(`${path}/series`, [])
    get(`${path}/series/lookup`, [series])
  }
  get(`${cinema}/qualityprofile`, profiles)
  get(`${cinema}/rootfolder`, [{ id: 1, path: "/movies" }, { id: 2, path: "/cinema" }])
  get(`${anime}/qualityprofile`, profiles)
  get(`${anime}/rootfolder`, [{ id: 1, path: "/series" }, { id: 2, path: "/anime" }])
  get("/radarr/api/v3/collection", [])
  get(`${cinema}/collection`, [{ id: 77, tmdbId: collection.id, monitored: false }])
  upstream.route(`PUT ${cinema}/collection`, 200, [])
  upstream.route(`POST ${cinema}/movie`, 201, { ...movie, id: 101, monitored: true })
  upstream.route(`POST ${anime}/series`, 201, {
    ...series, id: 103, seriesType: "anime", monitored: true, monitorNewItems: "none",
    seasons: series.seasons.map(season => ({ ...season, monitored: season.seasonNumber === 2 })),
  })
  const parts = [movie, sequel].map(({ tmdbId, title, year }) => ({
    id: tmdbId, title, release_date: `${year}-01-01`, original_language: "en", poster_path: `/${tmdbId}.jpg`,
  }))
  for (const part of parts) get(`/tmdb/3/movie/${part.id}`, { ...part, belongs_to_collection: collection })
  get(`/tmdb/3/movie/${unknown.tmdbId}`, { id: unknown.tmdbId, title: unknown.title })
  const entries = process.env.MISSING_SEQUEL_POSTER === "1" ? [parts[0], { ...parts[1], poster_path: null }] : parts
  get(`/tmdb/3/collection/${collection.id}`, { ...collection, parts: entries })
  get("/tmdb/3/trending/movie/day", { results: parts })
  get(`/tmdb/3/find/${series.tvdbId}`, { tv_results: [{ id: 82002 }] })
  get("/tmdb/3/tv/82002", {
    id: 82002, name: series.title, original_language: "ja", external_ids: { tvdb_id: series.tvdbId },
  })
}

const button = (scope, name) => scope.getByRole("button", { name, exact: true })
const field = (scope, name) => ["Rule name", "Original language", "Search titles"].includes(name) ? scope.getByLabel(name, { exact: true }) : scope.getByRole("combobox", { name, exact: true })
const row = (scope, number) => scope.getByRole("region", { name: `Rule ${number}`, exact: true })

async function addRule(page, number, name, target, language, folder) {
  await button(page, "Add rule").click()
  const editor = row(page, number)
  await field(editor, "Rule name").fill(name)
  const tv = target.kind === "sonarr"
  if (tv) {
    await field(editor, "Media type").selectOption("tv")
    await field(editor, "Anime").selectOption("true")
  }
  await field(editor, "Original language").fill(language)
  await field(editor, tv ? "Sonarr connection" : "Radarr connection").selectOption(target.id)
  if (folder) {
    await field(editor, "Quality profile").selectOption("9")
    await field(editor, "Root folder").selectOption(folder)
  }
}

async function saveRules(page) {
  await button(page, "Save rules").click()
  await page.getByText("Request rules saved.", { exact: true }).waitFor()
}

export default async function ({ page, context, appURL, capture, navigate, api, upstream, assert }) {
  stubCatalog(upstream)
  const read = async path => {
    const response = await api("GET", path)
    assert.equal(response.status, 200, response.text)
    return response.json
  }
  const connections = await read("/api/connections")
  const radarr = connections.find(c => c.kind === "radarr")
  const sonarr = connections.find(c => c.kind === "sonarr")
  assert.deepEqual(await read("/api/requests/rules"), [], "Start a fresh seeded instance with --tmdb")
  const seed = async (kind, name, path) => {
    const response = await api("POST", "/api/connections", {
      uses: { requests: true }, kind, name, url: upstream.origin + path, credential: `fixture-${kind}-key`,
    })
    assert.equal(response.status, 201, response.text)
    return response.json
  }
  upstream.route("GET /musicbrainz/ws/2/release-group", 200, { "release-groups": [] })
  const movies = await seed("radarr", "Cinema", "/radarr-cinema")
  const shows = await seed("sonarr", "Anime TV", "/sonarr-anime")
  for (const name of ["calendar", "artist/lookup", "album/lookup", "artist", "album"]) {
    upstream.route(`GET /archive/api/v1/${name}`, 200, [])
  }
  const music = connections.find(c => c.kind === "lidarr") ?? await seed("lidarr", "Music", "/lidarr")
  const archive = await seed("lidarr", "Listening room", "/archive")
  const registry = await read("/api/connections")
  for (const kind of ["radarr", "sonarr", "lidarr"]) assert.equal(registry.filter(c => c.kind === kind).length, 2)

  const phone = { width: 390, height: 844 }
  const desktop = { width: 1440, height: 1000 }
  const popup = page.getByRole("dialog", { name: /^Request / })
  const close = async () => {
    await button(popup, "Close panel").click()
    await popup.waitFor({ state: "hidden" })
  }
  await navigate("Requests")
  await button(page, "Request rules").click()
  await button(page, "Add rule").waitFor()
  await capture("empty-390", "No rules yet. The owner can add the first rule.")
  await addRule(page, 1, "Other films", radarr, "")
  await addRule(page, 2, "English films", movies, "en", "/movies")
  await addRule(page, 3, "Japanese anime", shows, "ja", "/anime")
  await addRule(page, 4, "Home theater", movies, "", "/movies")
  await row(page, 4).getByLabel("Choice label").fill("Projector")
  await button(row(page, 2), "Move up").click()
  await saveRules(page)
  const saved = await read("/api/requests/rules")
  assert.deepEqual(saved.map(rule => [rule.name, rule.connectionId]), [
    ["English films", movies.id], ["Other films", radarr.id], ["Japanese anime", shows.id], ["Home theater", movies.id],
  ])
  assert.equal(saved[2].anime, true)
  await page.evaluate(() => window.scrollTo({ top: 0, behavior: "instant" }))
  await capture("rules-390", "The English rule takes priority over the broader movie rule. Anime targets Sonarr.")
  await page.setViewportSize(desktop)
  await capture("rules-1440", "Saved conditions, destinations and reorder controls")
  const firstName = field(row(page, 1), "Rule name")
  await firstName.fill("Unsaved draft")
  const other = await context.newPage()
  try {
    await other.goto(appURL + "/requests")
    await button(other, "Request rules").click()
    await field(row(other, 1), "Rule name").fill("Newer rules")
    await saveRules(other)
  } finally {
    await other.close()
  }
  await button(page, "Save rules").click()
  const stale = page.getByRole("alert").filter({ hasText: "changed in another tab" })
  await stale.waitFor()
  assert.equal(await firstName.inputValue(), "Unsaved draft")
  assert.equal((await read("/api/requests/rules"))[0].name, "Newer rules")
  await stale.scrollIntoViewIfNeeded()
  await capture("stale-rules-1440", "The draft is preserved without overwriting the other tab's changes")
  await button(page, "Discard changes").click()
  assert.equal(await firstName.inputValue(), "Newer rules")
  await firstName.fill("English films")
  await saveRules(page)
  await button(page, "Back to requests").click()

  const endpoint = appURL + "/api/requests"
  const routingCalls = []
  page.on("request", request => {
    const path = request.url().split("?")[0]
    if ([endpoint + "/preview", endpoint + "/rules", endpoint + "/options"].includes(path)) routingCalls.push(path)
  })
  const writes = () => upstream.requests().filter(r => r.method !== "GET" && r.path.includes("/api/v3/"))
  const after = async (trigger, path, status) => {
    const [response] = await Promise.all([
      page.waitForResponse(r => r.url() === endpoint + path && r.request().method() === "POST"),
      trigger(),
    ])
    assert.equal(response.status(), status, await response.text())
    return response.json()
  }
  const preview = async (trigger, target, reason) => {
    const before = upstream.requests().length
    const previous = writes().length
    assert.deepEqual(routingCalls, [], "No per-card routing calls")
    const result = await after(trigger, "/preview", 200)
    assert.equal(result.connectionId, target.id)
    assert.match(result.reason, reason)
    await popup.getByText(result.reason, { exact: true }).first().waitFor()
    await popup.getByText(target.name, { exact: true }).first().waitFor()
    assert.deepEqual(routingCalls.splice(0), [endpoint + "/preview"], "One preview supplies settings and routing")
    const calls = upstream.requests().slice(before).filter(r => r.path.includes("/api/v3/"))
    const lookup = calls.filter(r => r.path.endsWith("/lookup"))
    assert.ok(lookup.length <= 1, "At most one title lookup on open")
    const base = new URL(target.url).pathname + "/api/v3"
    assert.deepEqual(calls.filter(r => !lookup.includes(r)).map(r => r.path).sort(), [
      base + "/qualityprofile", base + "/rootfolder",
    ], "Read settings only once, on the selected destination")
    assert.equal(writes().length, previous, "Preview sends no writes")
    return result
  }
  const visitTitle = async (item, connection) => {
    const address = item.tmdbId ? "/movie/" + item.tmdbId : "/tv/" + item.tvdbId
    await Promise.all([
      page.waitForResponse(r => r.url().startsWith(endpoint + "/search?") && r.ok()),
      page.goto(`${appURL}${address}?connectionId=${connection.id}`),
    ])
    await page.getByRole("heading", { name: item.title, exact: true }).waitFor()
  }
  const openTitle = () => button(page, /^Request( options)?$/).click()
  const requestMovie = button(popup, "Request movie")
  const confirm = async submit => {
    await button(popup, "Confirm destination").waitFor()
    assert.ok(await submit.isDisabled(), "Destination must be confirmed before submission")
    await button(popup, "Confirm destination").click()
    assert.ok(await submit.isEnabled())
  }

  await page.setViewportSize(phone)
  await navigate("Search")
  await field(page, "Radarr connection").selectOption(radarr.id)
  await field(page, "Sonarr connection").selectOption(sonarr.id)
  await field(page, "Search titles").fill("Northbound")
  await button(page, "Search").click()
  const title = page.getByRole("link", { name: "View movie: Northbound", exact: true })
  await title.waitFor()
  await page.getByRole("link", { name: "View TV: Northbound Express", exact: true }).waitFor()
  await capture("search-390", "Movie and series results on the original connections before routing")
  await Promise.all([
    page.waitForResponse(r => r.url().startsWith(endpoint + "/search?") && r.ok()),
    title.click(),
  ])
  await page.waitForURL(url => url.href.startsWith(appURL + "/movie/" + movie.tmdbId))
  await page.getByRole("heading", { name: movie.title, exact: true }).waitFor()
  const first = await preview(openTitle, movies, /English films/)
  assert.equal(first.originalLanguage, "en")
  assert.equal(await field(popup, "Quality profile").inputValue(), "9")
  assert.equal(await field(popup, "Root folder").inputValue(), "/movies")
  await capture("from-search-390", "Request from the search result shows Cinema and the first matching rule", popup)
  await preview(() => field(popup, "Radarr connection").selectOption(radarr.id), radarr, /override/i)
  assert.equal(await field(popup, "Root folder").inputValue(), "/radarr")
  await capture("owner-override-390", "The owner's explicit choice switches back to Radarr for this request", popup)
  await close()

  await visitTitle(unknown, radarr)
  const fallback = await preview(openTitle, radarr, /Other films/)
  assert.equal(fallback.originalLanguage, "")
  await popup.getByText(/Original language.*Unknown/).waitFor()
  await capture("unknown-390", "Unknown language skips the English rule", popup)
  upstream.route("GET /radarr/api/v3/movie", 200, [{ ...unknown, id: 17, hasFile: true }])
  await after(() => requestMovie.click(), "", 409)
  await popup.getByText(fallback.reason, { exact: true }).waitFor()
  await popup.getByText("This title keeps its existing profile and folder.").waitFor()
  assert.equal(await field(popup, "Quality profile").count(), 0)
  assert.deepEqual(routingCalls.splice(0), [endpoint + "/preview"])
  await confirm(requestMovie)
  assert.deepEqual(writes(), [])
  await capture("existing-390", "A newly managed movie keeps its settings without prompting for another profile", popup)
  const chosen = await after(() => field(popup, "Request choice").selectOption("Projector"), "/preview", 200)
  assert.equal(chosen.connectionId, movies.id)
  assert.equal(chosen.qualityProfileId, 9)
  assert.equal(chosen.managed, false)
  assert.match(chosen.reason, /Home theater/)
  await confirm(requestMovie)
  await capture("independent-390", "A title already in Radarr can use the owner's choice on Cinema", popup)
  assert.deepEqual(writes(), [])
  assert.deepEqual(routingCalls.splice(0), [endpoint + "/preview"])
  upstream.route("GET /radarr/api/v3/movie", 200, [])
  await close()

  upstream.route(`GET ${cinema}/qualityprofile`, 200, profiles.slice(0, 1))
  await visitTitle(movie, radarr)
  const broken = await preview(openTitle, movies, /English films/)
  assert.match(broken.problem, /profile/i)
  await popup.getByRole("alert").waitFor()
  assert.ok(await requestMovie.isDisabled(), "A missing profile cannot fall through to the broader rule")
  await capture("profile-missing-390", "Unavailable profile blocks the request and offers recovery", popup)
  upstream.route(`GET ${cinema}/qualityprofile`, 200, profiles)
  const repaired = await preview(() => button(popup, "Try again").click(), movies, /English films/)
  assert.equal(repaired.reason, first.reason)
  await confirm(requestMovie)
  await capture("profile-restored-390", "The same title can be requested after repair and confirmation", popup)
  upstream.route(`GET ${cinema}/movie`, 503, {})
  await after(() => requestMovie.click(), "", 502)
  const outage = popup.getByRole("alert")
  await outage.waitFor()
  assert.ok((await outage.innerText()).includes(movies.name))
  assert.match(await outage.innerText(), /check existing titles/i)
  assert.equal(writes().length, 0, "An unreachable destination prevents an unverified add")
  await outage.scrollIntoViewIfNeeded()
  await capture("unreachable-390", "The error names the selected Radarr whose inventory could not be checked", popup)
  upstream.route(`GET ${cinema}/movie`, 200, [])
  await close()

  await page.setViewportSize(desktop)
  const beforeDiscover = upstream.requests().length
  await navigate("Discover")
  const card = page.getByRole("article").filter({ has: page.getByRole("heading", { name: movie.title, exact: true }) })
  const discover = button(card, "Request through Radarr")
  await discover.waitFor()
  const reads = upstream.requests().slice(beforeDiscover).filter(r => r.path.includes("/api/v3/"))
  assert.deepEqual(reads.map(r => r.path).sort(), [
    "/radarr/api/v3/movie", cinema + "/movie", "/sonarr/api/v3/series", anime + "/series",
  ].sort(), "Discover reads each arr once for the entire grid")
  upstream.route("GET /radarr/api/v3/movie/lookup", 200, [])
  await page.reload()
  await discover.click()
  const lookupSource = field(popup, "Radarr lookup source")
  await lookupSource.waitFor()
  await capture("lookup-1440", "A missing title can be looked up on the other Radarr", popup)
  await preview(() => lookupSource.selectOption(movies.id), movies, /English films/)
  await close()
  upstream.route("GET /radarr/api/v3/movie/lookup", 200, [movie, sequel, unknown])
  await page.reload()
  await discover.waitFor()
  const discovered = await preview(() => discover.click(), movies, /English films/)
  assert.equal(discovered.reason, first.reason)
  await capture("discover-1440", "Discover shows the same first match and destination over its movie grid")
  await confirm(requestMovie)
  const editor = await context.newPage()
  try {
    await editor.goto(appURL + "/requests")
    await button(editor, "Request rules").click()
    await field(row(editor, 1), "Root folder").selectOption("/cinema")
    await saveRules(editor)
  } finally {
    await editor.close()
  }
  const [live] = await Promise.all([
    page.waitForResponse(r => r.url() === endpoint + "/preview" && r.request().postDataJSON().live === true),
    after(() => requestMovie.click(), "", 409),
  ])
  const updated = await live.json()
  assert.equal(updated.rootFolderPath, "/cinema")
  assert.notEqual(updated.routeToken, discovered.routeToken)
  await button(popup, "Confirm destination").waitFor()
  assert.equal(await field(popup, "Root folder").inputValue(), "/cinema")
  assert.deepEqual(routingCalls.splice(0), [endpoint + "/preview"])
  assert.deepEqual(writes(), [], "Previews and stale submission leave all four arrs untouched")
  assert.deepEqual(await read("/api/requests"), [])
  await capture("changed-1440", "The other tab changed the rule. Submission waits for confirmation of the new folder.", popup)
  await confirm(requestMovie)
  await after(() => requestMovie.click(), "", 201)
  await button(popup, "Request accepted").waitFor()
  assert.deepEqual(writes().map(r => r.path), [cinema + "/movie"])
  const single = JSON.parse(writes()[0].body)
  assert.equal(single.tmdbId, movie.tmdbId)
  assert.deepEqual(single.addOptions, { monitor: "movieOnly", searchForMovie: true })
  await capture("movie-accepted-1440", "Cinema accepted only Northbound in the corrected folder", popup)
  await close()

  upstream.route(`POST ${cinema}/movie`, 201, { ...sequel, id: 102, monitored: true })
  await visitTitle(sequel, radarr)
  await preview(openTitle, movies, /English films/)
  const beforeCollection = upstream.requests().length
  const group = await after(() => popup.getByRole("radio", { name: collection.name }).check(), "/preview", 200)
  assert.deepEqual(group.parts.map(part => [part.tmdbId, part.connectionId, part.reason]), [
    [movie.tmdbId, movies.id, first.reason], [sequel.tmdbId, movies.id, first.reason],
  ])
  const parts = popup.getByRole("region", { name: "Collection movies" })
  await parts.getByText(sequel.title, { exact: true }).and(parts.locator(".collection-part-title")).waitFor()
  const collectionReads = upstream.requests().slice(beforeCollection).filter(r => r.path.includes("/api/v3/"))
  assert.deepEqual(collectionReads.map(r => r.path).sort(), [
    cinema + "/collection", cinema + "/movie", cinema + "/qualityprofile", cinema + "/rootfolder",
  ], "Collection preview reads settings and membership once for both movies")
  assert.equal(await parts.getByText(first.reason, { exact: true }).count(), 2)
  assert.deepEqual(routingCalls.splice(0), [endpoint + "/preview"])
  assert.equal(writes().length, 1, "Previewing the entire collection does not add the sequel or start monitoring")
  await capture("collection-1440", "Both collection members display the same first match", popup)
  await page.setViewportSize(phone)
  await parts.scrollIntoViewIfNeeded()
  await capture("collection-390", "The collection lists both movies and their reasons on a phone", popup)
  const monitor = button(popup, "Request 2 movies and monitor collection")
  for (const [profile, present] of [["4", true], ["9", false], ["4", false], ["9", true], ["4", false], ["9", false]]) {
    upstream.route(`GET ${cinema}/movie`, 200, present ? [{ ...movie, id: 101, monitored: true }] : [])
    const before = upstream.requests().length
    await after(() => field(popup, "Quality profile").selectOption(profile), "/preview", 200)
    await (present ? button(popup, "Request 1 movie and monitor collection") : monitor).waitFor()
    assert.equal(await parts.getByText("In Cinema", { exact: true }).count(), Number(present))
    assert.deepEqual(routingCalls.splice(0), [endpoint + "/preview"])
    assert.equal(upstream.requests().slice(before).filter(r => r.path === cinema + "/movie").length, 1)
    assert.equal(writes().length, 1, "Revisiting a profile refreshes membership without adding movies")
  }
  const tagReads = () => upstream.requests().filter(r => r.path.endsWith("/tag"))
  assert.equal(tagReads().length, 0, "Neither cards nor untagged previews look up tags")
  upstream.route(`GET ${cinema}/tag`, 200, [{ id: 7, label: "matinee" }])
  await button(popup, "Choose tags").click()
  const batch = await after(() => field(popup, "Add tag").selectOption("7"), "/preview", 200)
  assert.deepEqual(batch.tags, [{ id: 7, label: "matinee" }])
  assert.ok(batch.parts.every(part => part.tags[0].label === "matinee"))
  await popup.getByText("Request tags · matinee").waitFor()
  await monitor.waitFor()
  await capture("collection-tags-390", "The collection confirmation includes the selected Radarr tag", popup)
  assert.deepEqual(routingCalls.splice(0), [endpoint + "/preview"])
  await confirm(monitor)
  upstream.route(`GET ${cinema}/movie?tmdbId=${movie.tmdbId}`, 200, [{ ...movie, id: 101, monitored: true, tags: [42] }])
  upstream.route(`PUT ${cinema}/movie/editor`, 503, {})
  const failed = await after(() => monitor.click(), "", 200)
  assert.deepEqual(failed.collection.tagFailures, [movie.tmdbId])
  assert.equal(failed.collection.monitoring, "monitored")
  const results = popup.getByRole("region", { name: "Collection request results" })
  await results.getByText("Could not apply tags to Northbound. Check that the movie is still in Cinema before retrying.").waitFor()
  const retry = button(popup, "Retry collection")
  await retry.waitFor()
  await popup.getByText(/Retry checks the whole collection.*accepted request on this server/).waitFor()
  await capture("tag-retry-390", "One failed tag edit leaves the sequel and monitoring results visible for a retry", popup)
  upstream.route(`GET ${cinema}/movie?tmdbId=${sequel.tmdbId}`, 200, [{ ...sequel, id: 102, monitored: true, tags: [7] }])
  upstream.route(`PUT ${cinema}/movie/editor`, 200, [])
  const recovered = await after(() => retry.click(), "", 200)
  assert.equal(recovered.collection.tagFailures, undefined)
  await button(popup, "Collection monitored").waitFor()
  assert.equal(await popup.getByText(/Retry checks the whole collection/).count(), 0)
  for (const item of [movie, sequel]) await results.getByRole("link", { name: item.title, exact: true }).waitFor()
  await capture("monitored-390", "Both movie results are linked and Cinema monitors the collection", popup)
  await close()

  const refreshed = routingCalls.splice(0)
  assert.deepEqual(refreshed.filter(path => path !== endpoint + "/options"), [endpoint + "/preview"], "Only the partial failure refreshes the preview")
  await visitTitle(series, sonarr)
  const tv = await preview(openTitle, shows, /Japanese anime/)
  assert.equal(tv.originalLanguage, "ja")
  assert.equal(await field(popup, "Series type").inputValue(), "anime")
  await popup.getByRole("switch", { name: "Season 2", exact: true }).click()
  await capture("anime-390", "Anime TV is selected and only season two is requested", popup)
  await page.setViewportSize(desktop)
  await capture("anime-1440", "The anime rule selected Ultra HD and the anime root folder", popup)
  upstream.route(`GET ${anime}/tag`, 200, [{ id: 7, label: "subtitles" }])
  await button(popup, "Choose tags").click()
  const tvTags = await after(() => field(popup, "Add tag").selectOption("7"), "/preview", 200)
  assert.deepEqual(tvTags.tags, [{ id: 7, label: "subtitles" }])
  await popup.getByText("Request tags · subtitles").waitFor()
  await capture("series-tags-1440", "The same numeric ID resolves to the selected Sonarr's label", popup)
  const episodes = button(popup, "Request missing episodes")
  await confirm(episodes)
  await after(() => episodes.click(), "", 201)
  await popup.getByRole("link", { name: "Open saved request" }).waitFor()
  await close()
  const sent = writes()
  assert.deepEqual(sent.map(r => `${r.method} ${r.path}`), [
    `POST ${cinema}/movie`, `POST ${cinema}/movie`, `PUT ${cinema}/movie/editor`, `PUT ${cinema}/collection`,
    `PUT ${cinema}/movie/editor`, `PUT ${cinema}/collection`, `POST ${anime}/series`,
  ])
  for (const request of sent) {
    assert.equal(request.hasCredential, true)
    const body = JSON.parse(request.body)
    if (request.path.endsWith("/movie/editor")) {
      assert.deepEqual(body, { movieIds: [101], tags: [7], applyTags: "add" })
      continue
    }
    assert.equal(body.qualityProfileId, 9)
    assert.equal(body.rootFolderPath, request.path.startsWith(cinema) ? "/cinema" : "/anime")
  }
  const second = JSON.parse(sent[1].body)
  assert.equal(second.tmdbId, sequel.tmdbId)
  assert.deepEqual(second.tags, [7])
  assert.deepEqual(second.addOptions, { monitor: "movieAndCollection", searchForMovie: true })
  const monitoring = JSON.parse(sent[3].body)
  assert.deepEqual(monitoring.collectionIds, [77])
  assert.equal(monitoring.monitored, true)
  const show = JSON.parse(sent.at(-1).body)
  assert.equal(show.tvdbId, series.tvdbId)
  assert.deepEqual(show.tags, [7])
  assert.equal(show.seriesType, "anime")
  assert.equal(show.monitorNewItems, "none")
  assert.deepEqual(show.seasons.filter(s => s.monitored).map(s => s.seasonNumber), [2])
  assert.equal(show.addOptions.searchForMissingEpisodes, true)
  await navigate("Requests")
  for (const item of [movie, sequel, series]) {
    await page.getByRole("link", { name: `View request: ${item.title}`, exact: true }).waitFor()
  }
  const requests = await read("/api/requests")
  assert.deepEqual(requests.map(r => [r.tmdbId ?? r.tvdbId, r.connectionId, r.state]).sort(), [
    [movie.tmdbId, movies.id, "accepted"], [sequel.tmdbId, movies.id, "accepted"], [series.tvdbId, shows.id, "accepted"],
  ])
  await capture("requests-1440", "Two movie requests and one series request saved on the matching destinations")
  await page.setViewportSize(phone)
  const artist = { artistName: "Paper Sun", foreignArtistId: "11111111-1111-4111-8111-111111111111" }
  const lidarr = "/archive/api/v1"
  upstream.route("GET /lidarr/api/v1/artist/lookup", 200, [artist])
  upstream.route(`GET ${lidarr}/qualityprofile`, 200, [{ id: 8, name: "Lossless" }])
  upstream.route(`GET ${lidarr}/rootfolder`, 200, [{ id: 4, path: "/records", defaultMetadataProfileId: 2 }])
  upstream.route(`GET ${lidarr}/artist/lookup`, 200, [artist])
  upstream.route(`POST ${lidarr}/artist`, 201, { ...artist, id: 17, monitored: true })
  await button(page, "Request rules").click()
  await button(page, "Add rule").click()
  const rule = row(page, 5)
  await field(rule, "Rule name").fill("Listening room albums")
  await field(rule, "Media type").selectOption("music")
  await rule.getByLabel("Choice label").fill("Records")
  assert.equal(await rule.getByLabel("Original language").count(), 0)
  await field(rule, "Lidarr connection").selectOption(archive.id)
  await field(rule, "Quality profile").selectOption("8")
  await field(rule, "Root folder").selectOption("/records")
  const musicTags = [{ id: 7, label: "listen" }, { id: 8, label: "weekend" }]
  upstream.route(`GET ${lidarr}/tag`, 200, musicTags)
  await button(rule, "Choose tags").click()
  await field(rule, "Add tag").selectOption("7")
  const readsBeforeTyping = tagReads().length
  await field(rule, "Rule name").pressSequentially(" test")
  await field(rule, "Rule name").fill("Listening room albums")
  assert.equal(tagReads().length, readsBeforeTyping, "Typing does not look up tags")
  await capture("rule-tags-390", "One existing artist tag is selected in the music rule", rule)
  await saveRules(page)
  await rule.scrollIntoViewIfNeeded()
  await capture("music-rule-390", "A custom music choice selects the second Lidarr and its quality profile", rule)
  await page.goto(`${appURL}/artist/${artist.foreignArtistId}?connectionId=${music.id}`)
  const monitorArtist = button(page, "Monitor artist")
  await after(() => monitorArtist.click(), "/preview", 200)
  const dialog = page.getByRole("dialog", {name: "Monitor Paper Sun"})
  const selected = await after(() => field(dialog, "Request choice").selectOption("Records"), "/preview", 200)
  assert.equal(selected.connectionId, archive.id)
  assert.deepEqual(selected.tags, [musicTags[0]])
  await button(dialog, "Choose tags").click()
  const merged = await after(() => field(dialog, "Add tag").selectOption("8"), "/preview", 200)
  assert.deepEqual(merged.tags, musicTags)
  await dialog.getByText("Request tags · listen, weekend").waitFor()
  assert.match(selected.reason, /Listening room albums/)
  const submitArtist = button(dialog, "Monitor artist")
  await button(dialog, "Confirm destination").waitFor()
  assert.ok(await submitArtist.isDisabled())
  await button(dialog, "Confirm destination").scrollIntoViewIfNeeded()
  await capture("music-choice-390", "An artist request waits for confirmation of the chosen Lidarr", dialog)
  await button(dialog, "Confirm destination").click()
  assert.equal(upstream.requests().filter(r => r.method !== "GET" && r.path.includes("/api/v1/")).length, 0)
  upstream.route(`GET ${lidarr}/tag`, 200, [musicTags[0], { id: 8, label: "different" }])
  await after(() => submitArtist.click(), "", 409)
  await dialog.getByText(/A tag was removed or renamed/).waitFor()
  assert.ok(await submitArtist.isDisabled())
  assert.equal(upstream.requests().filter(r => r.method !== "GET" && r.path.includes("/api/v1/")).length, 0)
  await capture("renamed-tag-390", "Renaming a tag blocks submission and preserves the request for correction", dialog)
  await after(() => button(dialog, "Remove tag weekend").click(), "/preview", 200)
  await button(dialog, "Choose tags").click()
  await after(() => field(dialog, "Add tag").selectOption("8"), "/preview", 200)
  await dialog.getByText("Request tags · listen, different").waitFor()
  await button(dialog, "Confirm destination").click()
  await after(() => submitArtist.click(), "", 201)
  const adds = upstream.requests().filter(r => r.method !== "GET" && r.path.includes("/api/v1/"))
  assert.deepEqual(adds.map(r => r.path), [lidarr + "/artist"])
  const payload = JSON.parse(adds[0].body)
  assert.deepEqual(payload.tags, [7, 8])
  assert.equal(payload.qualityProfileId, 8)
  assert.equal(payload.rootFolderPath, "/records")
  assert.equal(payload.foreignArtistId, artist.foreignArtistId)
  assert.deepEqual(upstream.requests().filter(r => r.unexpected), [])
}
