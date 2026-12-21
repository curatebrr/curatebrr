// SPDX-License-Identifier: GPL-2.0-or-later

import { check, editGroups, saveGroups, selectGroups, sourceLabels } from "./settings.mjs"
import { readFileSync, writeFileSync } from "node:fs"
import path from "node:path"

export default async function ({ page, context, origin, appURL, capture, navigate, upstream, assert, api }) {
  const run = JSON.parse(readFileSync(".evidence/verify/instance.json"))
  const settings = await context.newPage()
  await settings.goto(appURL + "/connections")
  const choose = async mode => {
    const dialog = await editGroups(settings)
    await check(dialog,"Availability").uncheck()
    for(const [source,label] of Object.entries(sourceLabels))await check(dialog,label).setChecked(source===mode)
    if(mode==="direct"){
      await selectGroups(dialog,1)
      await check(dialog,"Discover").uncheck()
      await dialog.getByRole("button",{name:"Turn off Recently added everywhere"}).click()
    }
    await saveGroups(settings,dialog)
  }
  const artist = { id: 7, artistName: "Radiohead", foreignArtistId: "a74b1b7f-71a5-4011-9441-d0b5e4122711",
    posterUrl: "https://assets.fanart.tv/fanart/music/radiohead.jpg" }
  const album = { id: 11, artist, title: "In Rainbows", foreignAlbumId: "6e335887-60ba-38f0-95af-fae7774336bf",
    releaseDate: "2026-12-21", posterUrl: "https://coverartarchive.org/release-group/album/front" }
  const film = { tmdbId: 1233413, title: "Sinners", year: 2025, images: [{ coverType: "poster", remoteUrl: "https://image.tmdb.org/t/p/w342/test.jpg" }] }
  const show = { tvdbId: 371980, title: "Severance", posterUrl: "https://artworks.thetvdb.com/show.jpg" }
  await page.getByText("Sinners", { exact: true }).first().waitFor()
  assert.ok(upstream.requests().some(r => r.path.startsWith("/tmdb/")), "bundled TMDB key must work before opt-out")
  upstream.route("GET /radarr/api/v3/movie/lookup", 200, [film, { tmdbId: 42, title: "Snow", posterUrl: "https://other.invalid/snow.jpg" }])
  upstream.route("GET /sonarr/api/v3/series/lookup", 200, [show])
  upstream.route("GET /lidarr/api/v1/artist/lookup", 200, [artist])
  upstream.route("GET /lidarr/api/v1/artist", 200, [{ ...artist, posterUrl: "https://images.lidarr.audio/photo.png" }])
  upstream.route("GET /lidarr/api/v1/album/lookup", 200, [])
  upstream.route("GET /lidarr/api/v1/album", 200, [album])
  upstream.route("GET /lidarr/api/v1/calendar", 200, [album])
  await navigate("Account")
  const hosts = []
  await context.route("**/*", route => {
    const url = new URL(route.request().url())
    if (url.origin === origin) return route.continue()
    hosts.push(url.host)
    return ["image.tmdb.org", "artworks.thetvdb.com"].includes(url.hostname) ? route.fallback() : route.abort()
  })
  const errors = []
  page.on("pageerror", e => errors.push(e.message))
  page.on("console", event => { if (event.type() === "error") errors.push(event.text()) })
  const connects = () => readFileSync(path.join(run.scratch, "connect.log"), "utf8").trim().split("\n")
  await choose("off")
  const before = connects().length
  const start = upstream.requests().length
  const evidence = {}
  const search = async () => {
    await navigate("Search")
    await page.getByLabel("Search titles", { exact: true }).fill("Sample")
    await page.getByRole("button", { name: "Search", exact: true }).click()
    for (const title of ["Sinners", "Snow", "Radiohead", "Severance"])
      await page.locator(".catalog-card").filter({ hasText: title }).first().waitFor()
  }
  for (const width of [1440, 390]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
    await page.goto(appURL + "/")
    await page.getByRole("heading", { name: "Home", exact: true }).waitFor()
    await navigate("Discover")
    await page.getByRole("heading", { name: "In Rainbows", exact: true }).waitFor()
    assert.equal(await page.locator(".catalog-poster img,.tmdb-attribution").count(), 0)
    await capture("albums-" + width, "Only the Lidarr calendar, with readable title art")
    await search()
    assert.equal(await page.locator(".poster-image").count(), 0)
    await capture("search-" + width, "Arr results have title art with all outside sources off")
    await page.getByRole("link", { name: "View movie: Sinners", exact: true }).click()
    await page.getByRole("heading", { level: 1, name: "Sinners", exact: true }).waitFor()
    await page.getByRole("button", { name: "Request", exact: true }).waitFor()
    await page.locator(".title-page .status-loading, .watched-skeleton").first().waitFor({ state: "hidden" })
    assert.equal(await page.getByText("TMDB details unavailable.").count(), 0)
    assert.equal(await page.locator(".title-poster img, .title-glow").count(), 0)
    await capture("movie-" + width, "Direct title route works without TMDB metadata or art")
    await page.goBack()
    await page.getByRole("link", { name: "View movie: Sinners", exact: true }).waitFor()
  }
  for (const kind of ["artist/" + artist.foreignArtistId, "album/" + album.foreignAlbumId])
    assert.equal((await api("GET", "/api/music-art/" + kind)).status, 404)
  assert.deepEqual(upstream.requests().slice(start).map(r => r.path).filter(path => /^\/(fanart|covers|assets|lidarr-art|musicbrainz)\//.test(path)), [])
  evidence.off = { hosts: [...hosts], connects: connects().slice(before), tmdb: upstream.requests().slice(start).filter(r => r.path.startsWith("/tmdb/")).length, errors: [...errors] }
  assert.deepEqual(evidence.off, { hosts: [], connects: [], tmdb: 0, errors: [] })
  await choose("tmdbApi")
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto(appURL + "/discover")
  await page.getByRole("heading", { name: "Trending movies", exact: true }).waitFor()
  assert.equal(await page.locator(".poster-image").count(), 0)
  assert.deepEqual(hosts, [])
  await capture("metadata", "Video and album rows without remote images")
  evidence.metadata = { tmdb: upstream.requests().slice(start).filter(r => r.path.startsWith("/tmdb/")).length, hosts: [...hosts] }
  assert.ok(evidence.metadata.tmdb > 0)
  await choose("tmdbImages")
  await page.goto(appURL + "/search")
  await search()
  await page.locator('img[src*="image.tmdb.org"]').first().evaluate(img => img.decode())
  assert.deepEqual([...new Set(hosts)], ["image.tmdb.org"])
  await capture("images", "Only the TMDB poster returned by Radarr loads")
  evidence.images = { hosts: [...hosts] }
  await page.goto("about:blank")
  const png = { fixturePNG: "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=" }
  const fanart = "/fanart/v3.2/music/" + artist.foreignArtistId
  const cover = "/covers/release-group/" + album.foreignAlbumId + "/front-500"
  upstream.route("GET " + fanart, 200, { artistthumb: [{ url: "https://assets.fanart.tv/radiohead.png" }] })
  upstream.route("GET /assets/radiohead.png", 200, png)
  upstream.route("GET " + cover, 200, png)
  upstream.route("GET /lidarr-art/photo.png", 200, png)
  const artistPath = "/api/music-art/artist/" + artist.foreignArtistId
  const albumPath = "/api/music-art/album/" + album.foreignAlbumId
  const outside = offset => upstream.requests().slice(offset).map(r => r.path)
    .filter(path => /^\/(tmdb|fanart|covers|assets|lidarr-art|musicbrainz)\//.test(path))
  for (const [source, url, expected] of [
    ["fanart", artistPath, [fanart, "/assets/radiohead.png"]],
    ["coverArtArchive", albumPath, [cover]],
    ["remotePosters", artistPath, ["/lidarr-art/photo.png"]],
  ]) {
    await choose(source)
    const offset = upstream.requests().length
    for (let read = 0; read < 2; read++) assert.equal((await api("GET", url)).status, 200, source)
    evidence[source] = outside(offset)
    assert.deepEqual(evidence[source], expected)
    await choose("off")
    assert.equal((await api("GET", url)).status, 404)
    assert.deepEqual(outside(offset), expected)
  }
  hosts.length = 0
  await choose("tvdbImages")
  await page.goto(appURL + "/search")
  await search()
  await page.locator('img[src*="artworks.thetvdb.com"]').first().evaluate(img => img.decode())
  evidence.tvdbImages = [...new Set(hosts)]
  assert.deepEqual(evidence.tvdbImages, ["artworks.thetvdb.com"])
  await page.goto("about:blank")
  upstream.route("GET /musicbrainz/ws/2/release-group", 200, { "release-groups": [] })
  await choose("musicBrainz")
  hosts.length = 0
  const offset = upstream.requests().length
  await page.goto(appURL + "/search")
  await search()
  evidence.musicBrainz = outside(offset)
  assert.deepEqual(evidence.musicBrainz, ["/musicbrainz/ws/2/release-group"])
  assert.deepEqual(hosts, [])
  // Start with no catalog state in the browser. Only the Requests responses can supply permissions.
  await page.goto("about:blank")
  await choose("direct")
  const direct = await context.browser().newPage({
    storageState: await context.storageState(), viewport: page.viewportSize(), colorScheme: "dark",
  })
  const logStart = connects().length
  const directStart = upstream.requests().length
  const status = Promise.withResolvers()
  try {
    direct.on("pageerror", error => errors.push(error.message))
    evidence.gated = []
    direct.on("request", request => {
      const pathname = new URL(request.url()).pathname
      if (/\/api\/(streams|titles\/movie\/\d+\/watch|stats\/watch|plays|discover|recently-added|mismatches|servers)$/.test(pathname)) evidence.gated.push(pathname)
    })
    direct.on("response", response => {
      if (response.status() < 400) return
      const pathname = new URL(response.url()).pathname
      errors.push(response.status() + " " + pathname)
    })
    await direct.route("**/*", route => {
      const url = new URL(route.request().url())
      if (url.origin === origin) return route.continue()
      hosts.push(url.host)
      return route.abort()
    })
    await direct.route("**/api/requests/title?*", async route => {
      const response = await route.fetch()
      await status.promise
      await route.fulfill({ response })
    })
    await direct.addInitScript(() => {
      window.tmdbWarning = false
      new MutationObserver(() => {
        if (document.body?.textContent.includes("TMDB details unavailable")) window.tmdbWarning = true
      }).observe(document, { childList: true, subtree: true, characterData: true })
    })
    await direct.goto(appURL + "/movie/" + film.tmdbId)
    await direct.getByRole("heading", { level: 1, name: "Sinners", exact: true }).waitFor()
    const checking = direct.locator(".title-page .detail-section.status-loading")
    await checking.waitFor()
    const assertQuiet = async () => {
      assert.equal(await direct.evaluate(() => window.tmdbWarning), false)
      assert.equal(await direct.locator(".title-poster img, .title-glow").count(), 0)
      assert.deepEqual(hosts, [])
      assert.deepEqual(evidence.gated, [])
      assert.equal(await direct.locator(".monitor-link,.history-link,.watched,.nav a[href*=watching]").count(),0)
      assert.doesNotMatch(await direct.locator("main").innerText(),/Plays did not load|Watched/)
    }
    await assertQuiet()
    status.resolve()
    await checking.waitFor({ state: "hidden" })
    await direct.getByRole("button", { name: "Request", exact: true }).waitFor()
    await assertQuiet()
    await capture("direct", "Movie link with Playback and Discover off after delayed status", direct.locator("body"))
    await direct.setViewportSize({ width:390,height:844 })
    await assertQuiet()
    await capture("direct-phone","Only the enabled movie actions remain on phone",direct.locator("body"))
    evidence.direct = { hosts: [...hosts], connects: connects().slice(logStart), outside: outside(directStart) }
    assert.deepEqual(evidence.direct, { hosts: [], connects: [], outside: [] })
  } finally {
    status.resolve()
    await direct.close()
    await settings.close()
  }
  evidence.errors = errors
  writeFileSync(path.join(run.evidence, "sources.json"), JSON.stringify(evidence, null, 2))
  assert.deepEqual(errors, [])
}
