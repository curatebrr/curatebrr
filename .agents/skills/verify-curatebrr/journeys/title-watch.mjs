// SPDX-License-Identifier: GPL-2.0-or-later

// Title pages with Watched: one movie reached from Requests, Search, a direct URL and an old
// request link; a movie with two plays and a held refresh reason; series episode progress;
// an artist page with track plays by album; the Watched states no plays, totals unknown and failed;
// and a request awaiting Silo's current-file agreement.
// Preconditions, in order:
//   python3 .agents/skills/verify-curatebrr/scripts/request-watch-seed.py seed
//   python3 .agents/skills/verify-curatebrr/scripts/request-watch-seed.py repair-confirmed   (Interstellar's Silo confirmation under its new TMDB id)
//   node $V fixture managed-title
//   node $V fixture title-watch
//   node $V fixture quiet-held "/server/library/Movies/Existing"   (right before drive: the dispatcher sends it soon after)
const interstellar = { id: 6, tmdbId: 157336, title: "Interstellar", year: 2014, titleSlug: "interstellar", hasFile: true }
const existing = { id: 9001, tmdbId: 70001, title: "Existing movie", titleSlug: "existing-movie", year: 2026, hasFile: true }
const awaiting = { id: 9002, tmdbId: 70002, title: "Awaiting movie", titleSlug: "awaiting-movie", year: 2026, hasFile: true }
const season = seasonNumber => ({
  seasonNumber,
  monitored: true,
  statistics: { episodeFileCount: 10, episodeCount: 10, totalEpisodeCount: 10 },
})
const signalLost = { id: 3, tvdbId: 1234, title: "Signal lost", year: 2024, titleSlug: "signal-lost", seasons: [season(1), season(2)] }
// Lidarr manages the artist (id 7), so Watched names it from Lidarr's library, not its lookup.
const artist = { id: 7, foreignArtistId: "5b11f4ce-a62d-471e-81fc-a69a8278c7da", artistName: "Known artist", monitored: false }
// Opening matches by MusicBrainz track id, Second song by title; Lidarr does not know Closing.
const albums = [{ id: 21, artistId: 7, foreignAlbumId: "first-light", title: "First light" }]
const tracks = [
  { albumId: 21, foreignTrackId: "track-opening", foreignRecordingId: "recording-opening", title: "Opening" },
  { albumId: 21, foreignTrackId: "track-second", foreignRecordingId: "recording-second", title: "Second song" },
]

export default async function ({ page, origin, capture, navigate, upstream, assert, until }) {
  upstream.route("GET /radarr/api/v3/movie/lookup", 200, [interstellar, existing, awaiting])
  upstream.route("GET /sonarr/api/v3/series/lookup", 200, [signalLost])
  upstream.route("GET /lidarr/api/v1/artist/lookup", 200, [artist])
  upstream.route("GET /lidarr/api/v1/artist", 200, [artist])
  upstream.route("GET /lidarr/api/v1/album", 200, albums)
  upstream.route("GET /lidarr/api/v1/track", 200, tracks)
  const titlePage = () => page.locator("article.title-page")
  // Movies and series read Watched; an artist's plays read Played.
  const watched = () => titlePage().getByRole("region", { name: /^(Watched|Played)$/ })
  const heading = name => titlePage().getByRole("heading", { level: 1, name, exact: true }).waitFor()

  // A movie with two plays across Silo and Plex, and a held refresh with its reason.
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
    await page.goto(`${origin}/movie/70001`)
    await watched().getByRole("rowheader", { name: "Mara" }).waitFor()
    const summary = await watched().locator("dl").first().textContent()
    assert.match(summary, /Plays\s*2/)
    assert.match(summary, /Users\s*2/)
    await watched().getByRole("rowheader", { name: "Theo" }).waitFor()
    await watched().getByText("Completed", { exact: true }).first().waitFor()
    await watched().getByRole("table").getByText(/Stopped at 40%/).waitFor()
    const history = await watched().getByRole("link", { name: "All plays in History", exact: true }).getAttribute("href")
    assert.equal(new URL(history, origin).pathname, "/watching")
    assert.equal(new URL(history, origin).searchParams.get("title"), "movie:70001")
    const refresh = titlePage().getByRole("region", { name: "Refresh and confirmation", exact: true })
    await refresh.getByText("Held", { exact: true }).first().waitFor()
    assert.match(
      await refresh.textContent(),
      /Silo was unavailable when this refresh was due\. Held work resumes after the folder's quiet period\. Last activity/,
      "A held refresh names its reason"
    )
    assert.equal(await refresh.getByRole("link", { name: "Media servers", exact: true }).getAttribute("href"), "/servers")
    await capture(`movie-page-${width}`, "Movie page: request, held refresh reason, Watched with two plays, events")
    await capture(`watched-populated-movie-${width}`, "Watched populated for a movie", watched())
    await capture(`refresh-held-${width}`, "Held refresh shows its reason", refresh)
  }

  // One movie, one page, whichever surface names it.
  await navigate("Requests")
  await page.getByRole("link", { name: "View request: Interstellar", exact: true }).click()
  await page.waitForURL(url => url.pathname === "/movie/157336")
  await watched().waitFor()
  await heading("Interstellar")
  await titlePage().getByRole("region", { name: "Request", exact: true }).waitFor()
  await titlePage().getByText("Confirmed on 1 of 1 media server", { exact: true }).waitFor()
  await titlePage().getByRole("button", { name: "View request progress", exact: false }).click()
  const target = titlePage().locator("#request-heading:focus")
  await target.waitFor()
  const { y } = await target.boundingBox()
  assert(y >= 0 && y < 100, "Request progress moves to the top of the viewport")
  await page.evaluate(() => window.scrollTo(0, 0))
  assert.doesNotMatch(
    await titlePage().locator(".service-row", { hasText: "Silo" }).first().textContent(),
    /Unknown/,
    "Current status and Refresh agree on Silo"
  )
  const events = titlePage().getByRole("region", { name: "Event log", exact: true })
  assert.match(await events.textContent(), /Radarr imported the file\./, "Each event says what happened")
  const lines = await events.locator("time").evaluateAll(times =>
    times.map(time => time.getBoundingClientRect().height / Number.parseFloat(getComputedStyle(time).lineHeight))
  )
  assert.ok(lines.length > 0 && lines.every(n => n < 1.5), `Event times stay on one line: ${lines}`)
  await capture("same-movie-from-requests", "Requests card opens the Interstellar title page")
  await navigate("Search")
  await page.getByLabel("Search titles", { exact: true }).fill("Interstellar")
  await page.getByRole("button", { name: "Search", exact: true }).click()
  await page.getByRole("link", { name: "View movie: Interstellar", exact: true }).click()
  await page.waitForURL(url => url.pathname === "/movie/157336")
  await heading("Interstellar")
  await titlePage().getByRole("region", { name: "Request", exact: true }).waitFor()
  await capture("same-movie-from-search", "Search result opens the same title page")
  await page.goto(`${origin}/movie/157336`)
  await watched().waitFor()
  await heading("Interstellar")
  await capture("same-movie-direct-url", "A direct URL opens the same title page")
  await page.goto(`${origin}/requests?requestId=w7-movie`)
  await page.waitForURL(url => url.pathname === "/movie/157336" && url.searchParams.has("connectionId"))
  await heading("Interstellar")
  await watched().getByText("No plays yet.", { exact: true }).waitFor()
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
    await capture(`watched-no-plays-${width}`, "Watched with no plays yet", watched())
  }

  // A series with episode progress per viewer.
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
    await page.goto(`${origin}/tv/1234`)
    await watched().getByRole("rowheader", { name: "Mara" }).waitFor()
    await watched().getByRole("table").getByText("15 of 20 episodes", { exact: true }).waitFor()
    await watched().getByRole("table").getByText(/On S2 · E7/).waitFor()
    await watched().getByRole("table").getByText(/Stopped S1 · E1 at 12%/).waitFor()
    await capture(`series-page-${width}`, "Series page with episode progress per viewer")
    await capture(`watched-series-${width}`, "Watched: N of M episodes and the latest episode", watched())
  }

  // An artist page: track plays, track total unknown without Plex library counts.
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
    await page.goto(`${origin}/artist/5b11f4ce-a62d-471e-81fc-a69a8278c7da`)
    await heading("Known artist")
    await titlePage().getByRole("heading", { level: 2, name: "Played", exact: true }).waitFor()
    await watched().getByRole("rowheader", { name: "Lu" }).waitFor()
    await watched().getByText("Track total unknown", { exact: false }).first().waitFor()
    assert.match(await watched().locator("dl").first().textContent(), /Plays\s*5/)
    const status = titlePage().locator(".detail-section", { has: page.getByRole("heading", { name: "Current status" }) })
    await status.getByText(/^Observed albums and tracks unknown/).waitFor()
    assert.equal(await status.getByText("plex unreachable (HTTP 503)", { exact: true }).count(), 1, "A problem shows once")
    await watched().getByText("Plays by album", { exact: true }).click()
    assert.deepEqual(await watched().getByRole("heading", { level: 3 }).allTextContents(), ["First light", "Album unknown"])
    const group = name => watched().locator(".watched-album", { has: page.getByRole("heading", { name, exact: true }) })
    assert.deepEqual(await group("First light").locator(".watched-unit-name").allTextContents(), ["Opening", "Second song"])
    assert.deepEqual(await group("Album unknown").locator(".watched-unit-name").allTextContents(), ["Closing"])
    // The disclosure click scrolls; a full-page capture draws fixed bars at the scroll offset.
    await page.evaluate(() => window.scrollTo(0, 0))
    await capture(`artist-page-${width}`, "Artist page with Played track plays")
    await capture(`watched-totals-unknown-${width}`, "Played with the track total unknown, never 0", watched())
  }

  // Failed: Lidarr cannot name the artist, so plays cannot be matched; Retry recovers.
  upstream.route("GET /lidarr/api/v1/artist", 503, { error: "Lidarr down" })
  upstream.route("GET /lidarr/api/v1/artist/lookup", 503, { error: "Lidarr down" })
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
    await page.goto(`${origin}/artist/5b11f4ce-a62d-471e-81fc-a69a8278c7da`)
    await watched().getByRole("button", { name: "Retry", exact: true }).waitFor()
    assert.match(await watched().getByRole("alert").textContent(), /Plays did not load\. Lidarr did not return the artist\./)
    await capture(`watched-failed-${width}`, "Watched failed with Retry", watched())
  }
  // Retry asks Lidarr again: proven while Lidarr is still down, so nothing else can clear the failure first.
  const retry = watched().getByRole("button", { name: "Retry", exact: true })
  const clickedAt = Date.now()
  await retry.click()
  await until(
    async () => upstream.requests().some(request => request.path.startsWith("/lidarr/api/v1/artist") && Date.parse(request.at) >= clickedAt),
    "Retry did not ask Lidarr again"
  )
  await retry.waitFor()
  // Once Lidarr answers, Watched may refetch by itself before a click lands; either path must reach the plays.
  upstream.route("GET /lidarr/api/v1/artist", 200, [artist])
  upstream.route("GET /lidarr/api/v1/artist/lookup", 200, [artist])
  const recovered = watched().getByRole("rowheader", { name: "Lu" })
  await Promise.race([recovered.waitFor(), retry.click().catch(() => {})])
  await recovered.waitFor()

  // Imported work Silo has not reported yet reads amber, not as a failure.
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
    await page.goto(`${origin}/movie/70002`)
    const request = titlePage().getByRole("region", { name: "Request", exact: true })
    const notice = request.getByText(/^Awaiting Silo current-file agreement.*Plex, Jellyfin and Emby cannot confirm it/)
    await notice.waitFor()
    assert.equal(await notice.getAttribute("role"), "status")
    assert.equal(await notice.evaluate(node => node.classList.contains("status-error")), false)
    await capture(`request-awaiting-${width}`, "Awaiting Silo current-file agreement reads as an amber notice", request)
  }

  const writes = upstream.requests().filter(request => request.method !== "GET")
  assert.deepEqual(writes, [], "Viewing title pages sends no write to any arr or media server")
}
