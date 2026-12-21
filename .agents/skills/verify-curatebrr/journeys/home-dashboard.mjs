// SPDX-License-Identifier: GPL-2.0-or-later

import { execFileSync } from "node:child_process"
import { readFileSync, writeFileSync } from "node:fs"
import path from "node:path"

// Run on a fresh `start --tmdb`. The journey runs `fixture watching` itself halfway, so the first
// half shows the seed's edge states (Plex Music not answering, no plays) and the second half real
// numbers, 0 and 3 streams arriving and ending without a reload, and where every link lands.
export default async function ({ page, origin, capture, api, upstream, assert, until }) {
  const run = JSON.parse(readFileSync(path.resolve(".evidence/verify/instance.json"), "utf8"))
  assert.equal(run.tmdb, true, "start the instance with --tmdb so New and trending has TMDB rows")
  const radiohead = "a74b1b7f-71a5-4011-9441-d0b5e4122711"
  const tomorrow = new Date(Date.now() + 86_400_000).toISOString().slice(0, 10)
  const lidarr = [{ artistName: "Radiohead", foreignArtistId: radiohead }]
  const calendar = [
    {
      id: 501,
      artistId: 31,
      foreignAlbumId: "verify-album",
      title: "Double Infinity",
      albumType: "Album",
      releaseDate: `${tomorrow}T00:00:00Z`,
      monitored: false,
      artist: { id: 31, foreignArtistId: radiohead, artistName: "Radiohead", monitored: true },
    },
  ]
  const script = value =>
    writeFileSync(path.join(run.scratch, "streams.json"), JSON.stringify({ lidarr, calendar, ...value }))
  const ago = minutes => new Date(Date.now() - minutes * 60_000).toISOString()
  const silo = (id, extra) => ({
    session_id: id,
    user_id: "u-mara",
    profile_id: "p-mara",
    profile_name: "Mara",
    username: "mara",
    media_item_id: "episode-tvdb-371980-2-7",
    media_title: "Chikhai Bardo",
    media_type: "episode",
    series_title: "Severance",
    season_number: 2,
    episode_number: 7,
    play_method: "direct",
    effective_play_method: "direct",
    file_duration: 3082,
    started_at: ago(31),
    updated_at: new Date().toISOString(),
    position_seconds: 1864,
    is_paused: false,
    client_ip: "192.168.1.20",
    stream_location: "local",
    client_name: "Infuse",
    device_platform: "tvOS",
    ...extra,
  })
  const plexTrack = {
    sessionKey: "21",
    // Its own key: the recorder keeps a rating key's title, and the watching journey uses live-track.
    ratingKey: "home-track",
    guid: "plex://track/home",
    Guid: [],
    type: "track",
    title: "Weird Fishes/Arpeggi",
    grandparentTitle: "Radiohead",
    duration: 318_000,
    viewOffset: 132_000,
    User: { id: "1", title: "Soren" },
    Session: { id: "live-21", location: "lan" },
    Player: { state: "playing", title: "Plexamp", product: "Plexamp", platform: "macOS", address: "192.168.1.31", local: true },
  }
  const arrival = silo("soren-1", {
    user_id: "u-theo",
    profile_id: "p-theo",
    profile_name: "Theo",
    media_item_id: "movie-tmdb-329865",
    media_title: "Arrival",
    media_type: "movie",
    series_title: "",
    season_number: null,
    episode_number: null,
    file_duration: 6960,
    position_seconds: 5100,
    is_paused: true,
    play_method: "transcode",
    effective_play_method: "transcode",
    stream_location: "remote",
    client_ip: "198.51.100.7",
    client_name: "Infuse",
    device_platform: "iOS",
    started_at: ago(90),
  })

  const row = name => page.getByRole("region", { name: new RegExp(`^${name}`) })
  const tiles = page.locator("article.home-tile")
  const both = async (label, expected) => {
    for (const width of [390, 1440]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 1000 })
      await capture(`${label}-${width}`, expected)
    }
    await page.setViewportSize({ width: 390, height: 844 })
  }
  const home = async () => {
    await page.goto(origin)
    await page.getByRole("heading", { name: "Home", exact: true }).waitFor()
  }
  const lands = async (link, pathname, heading) => {
    const href = await link.getAttribute("href")
    await link.click()
    await until(async () => new URL(page.url()).pathname === pathname, `${href} lands on ${pathname}`, 10_000)
    if (heading) await page.getByRole("heading", { name: heading, exact: true, level: 1 }).waitFor()
    else await page.getByRole("heading", { level: 1 }).first().waitFor()
    return href
  }

  // The seed: Silo answers with no streams, Plex Music is the seeded outage, and nothing has played.
  script({ plex: [], silo: [] })
  await home()
  assert.equal(new URL(page.url()).pathname, "/", "sign-in lands on Home at /")
  assert.equal(
    await page.getByRole("navigation", { name: "Primary" }).getByRole("link", { name: "Home", exact: true }).getAttribute("aria-current"),
    "page"
  )
  await row("Now playing").getByText(/^Plex Music did not answer/).waitFor()
  await row("Plays").getByText("No plays in the last 30 days").waitFor()
  await row("Recently played").getByText(/^No plays yet\./).waitFor()
  const trending = row("New and trending")
  await trending.getByRole("heading", { name: "Double Infinity", level: 3 }).waitFor()
  const order = await trending.getByRole("heading", { level: 3 }).allInnerTexts()
  assert.deepEqual(order, ["Severance", "Sinners", "Double Infinity", "The Last of Us", "One Battle After Another", "The Pitt", "Frankenstein"])
  await both("edge-empty", "Seed: Plex Music not answering is amber in Now playing; no plays yet; full New and trending mixes TV, movies and an album")

  execFileSync(process.execPath, [path.resolve(".agents/skills/verify-curatebrr/scripts/verify.mjs"), "fixture", "watching"], { stdio: "inherit" })
  script({ plex: [], silo: [] })
  await home()
  await page.evaluate(() => {
    window.__homeNoReload = true
  })
  const quiet = row("Now playing").getByText("Nothing is playing on Plex or Silo.")
  await quiet.waitFor({ timeout: 60_000 })
  assert.equal(await row("Now playing").locator(".home-quiet svg").count(), 1, "the quiet line leads with its icon")
  await row("Recently played").locator(".home-card:not(.skeleton)").first().waitFor()
  const phone = await page.evaluate(() => {
    const posters = document.querySelector('[aria-labelledby="home-recent"] .home-posters')
    const lefts = [...posters.children].map(card => card.getBoundingClientRect().left)
    const line = name => {
      const head = document.querySelector(`#${name}`).closest(".home-head")
      const title = head.querySelector("h2").getBoundingClientRect()
      const more = head.querySelector(".home-more").getBoundingClientRect()
      return more.top < title.bottom && more.bottom > title.top
    }
    return { third: posters.children[2].getBoundingClientRect().right, right: posters.getBoundingClientRect().right, fourth: lefts[3], now: line("home-now"), recent: line("home-recent") }
  })
  assert.ok(Math.abs(phone.third-phone.right)<1 && phone.fourth>phone.right,"three complete cards fit with the fourth beyond the edge")
  const shelf = row("Recently played").locator(".home-posters")
  await row("Recently played").getByRole("button",{name:"Next recent plays"}).click()
  await until(async()=>shelf.evaluate(el=>el.scrollLeft>=el.clientWidth-1),"Next advances a full shelf")
  await row("Recently played").getByRole("button",{name:"Previous recent plays"}).click()
  await until(async()=>shelf.evaluate(el=>el.scrollLeft===0),"Previous restores the shelf")
  const play=row("Recently played").getByRole("button",{name:/^Play details for/}).first()
  await play.click()
  const detail=page.getByRole("dialog")
  await detail.getByText("Play duration",{exact:true}).waitFor()
  await detail.getByText("Paused time",{exact:true}).waitFor()
  await detail.getByText("Stopped at",{exact:true}).waitFor()
  await capture("recent-play-390","Separate play duration, paused time and final position",detail)
  await page.keyboard.press("Escape")
  await detail.waitFor({state:"hidden"})
  assert.ok(await play.evaluate(el=>document.activeElement===el),"focus returns to the same play")
  assert.ok(phone.now && phone.recent, "Playing and History stay on their head lines at 390")
  const month = (await api("GET", `/api/stats/watch?period=30d&tz=${encodeURIComponent(Intl.DateTimeFormat().resolvedOptions().timeZone)}`)).json
  const week = (await api("GET", `/api/stats/watch?period=7d&tz=${encodeURIComponent(Intl.DateTimeFormat().resolvedOptions().timeZone)}`)).json
  assert.ok(month.plays > week.plays && week.plays > 0, "the watching fixture has plays in both periods")
  const watched = row("Plays")
  const tile = label => watched.locator(".stat", { has: page.getByText(label, { exact: true }) }).locator(".value")
  await until(async () => (await tile("Plays").innerText()) === month.plays.toLocaleString("en-US"), "Month plays equal Play stats at 30 days", 10_000)
  assert.equal(await tile("Top user").innerText(), month.topViewers[0].name)
  await row("Recently played").locator(".home-card:not(.skeleton)").first().waitFor()
  assert.equal(await row("Recently played").getByText(/^(Completed|Watched|Stopped at \d+%|Unknown)$/).count(), 0, "Recently played cards carry no play result")
  // Matched titles show the arr's remote poster; Dune: Part Two's arr offered none, so it keeps
  // its lettered card. No image points at an arr or carries a key.
  const recentCard = name => row("Recently played").locator(".home-card", { has: page.getByRole("heading", { name, exact: true }) }).first()
  // Bring even the offscreen artwork into view before checking every source.
  const frames = page.locator(".home-posters .catalog-poster.has-art")
  const sizes = () => frames.evaluateAll(cards => cards.map(card => [card.offsetWidth, card.offsetHeight]))
  const reserved = await sizes()
  for (const frame of await frames.all()) {
    await frame.scrollIntoViewIfNeeded()
    await frame.locator("img.poster-image").evaluate(image => image.decode())
  }
  assert.deepEqual(await sizes(), reserved, "loading art does not resize the cards")
  await page.evaluate(() => {
    for (const strip of document.querySelectorAll(".home-posters")) strip.scrollTo({ left: 0, behavior: "instant" })
    document.querySelector(".reading-pane").scrollTop=0
    window.scrollTo({ top: 0, behavior: "instant" })
  })
  await recentCard("Severance").locator("img.poster-image").waitFor()
  assert.equal(await recentCard("Severance").locator("img.poster-image").getAttribute("src"), "https://artworks.thetvdb.com/banners/posters/verify-severance.jpg")
  if (await recentCard("Dune: Part Two").count()) assert.equal(await recentCard("Dune: Part Two").locator("img").count(), 0, "Dune: Part Two keeps its lettered card")
  const sources = await page.locator("main img.poster-image, main img.home-stage-poster").evaluateAll(images => images.map(image => [image.src, image.naturalWidth]))
  for (const [src, width] of sources) {
    assert.match(src, /^https:\/\/(image\.tmdb\.org|artworks\.thetvdb\.com)\/[^?#]*$/, `poster ${src} is a remote TMDB or TVDB image`)
    assert.ok(width > 0, `poster ${src} loaded`)
  }
  await both("zero-streams", "No streams: the quiet line, then the month's numbers, New and trending and Recently played")

  await watched.getByRole("button", { name: "Week", exact: true }).click()
  await until(async () => (await tile("Plays").innerText()) === week.plays.toLocaleString("en-US"), "Week plays equal Play stats at 7 days", 10_000)
  assert.equal(await watched.getByText("Last 7 days").count(), 1)
  await page.reload()
  await page.getByRole("heading", { name: "Home", exact: true }).waitFor()
  await until(async () => (await tile("Plays").innerText()) === week.plays.toLocaleString("en-US"), "Week survives a reload", 10_000)
  assert.equal(await watched.getByRole("button", { name: "Week", exact: true }).getAttribute("aria-pressed"), "true")
  await page.setViewportSize({ width: 390, height: 844 })
  await capture("week-390", "Week chosen and remembered after a reload", watched)
  const weekStats = watched.getByRole("link", { name: "Play stats", exact: true })
  assert.equal(new URL(await weekStats.getAttribute("href"), origin).searchParams.get("period"), "7d")
  await watched.getByRole("button", { name: "Month", exact: true }).click()
  await until(async () => (await tile("Plays").innerText()) === month.plays.toLocaleString("en-US"), "Month again", 10_000)
  await page.evaluate(() => {
    window.__homeNoReload = true
  })

  script({ plex: [plexTrack], silo: [silo("mara-1"), arrival] })
  await until(async () => (await tiles.count()) === 3, "three stream tiles arrive without a reload", 60_000)
  await row("Now playing").getByText("3 streams · 1 transcoding · 1 remote").waitFor({ timeout: 30_000 })
  assert.equal(await page.evaluate(() => window.__homeNoReload), true, "page reloaded while streams arrived")
  const stageArt = name => tiles.filter({ hasText: name }).locator(".home-stage img.home-stage-poster")
  await stageArt("Arrival").waitFor()
  assert.equal(await stageArt("Arrival").getAttribute("src"), "https://image.tmdb.org/t/p/w342/verify-arrival.jpg")
  assert.equal(await stageArt("Severance").getAttribute("src"), "https://artworks.thetvdb.com/banners/posters/verify-severance.jpg")
  assert.equal(await stageArt("Weird Fishes").count(), 0, "the unmatched track keeps its lettered art")
  await capture("three-streams-390", "All three streams arrive without a reload")
  await page.setViewportSize({ width: 1440, height: 900 })
  const allStreams = row("Now playing").getByRole("link", { name: "See all streams" })
  await allStreams.waitFor()
  assert.equal(await tiles.count(), 2)
  await row("Now playing").getByText("3 streams · 1 transcoding · 1 remote").waitFor()
  await capture("three-streams-1440", "Two cards above Recently played, with the full count and a link to Playing")
  await allStreams.click()
  await until(async () => (await page.locator(".stream-open").count()) === 3, "Playing has all three streams")
  await page.goBack()
  await allStreams.waitFor()
  await page.setViewportSize({ width: 390, height: 844 })
  await until(async () => (await tiles.count()) === 3, "all streams return on narrow Home")

  const streamLink = row("Now playing").getByRole("link", { name: /^Stream details for Arrival,/ })
  await streamLink.click()
  await page.locator(".stream-detail").waitFor()
  await page.keyboard.press("Escape")
  await until(async () => new URL(page.url()).pathname === "/" && await streamLink.evaluate(el => el === document.activeElement), "Escape restores the stream on Home")

  script({ plex: [plexTrack], silo: [arrival] })
  await until(async () => (await tiles.count()) === 2, "the Severance stream ends without a reload", 30_000)
  assert.equal(await tiles.filter({ hasText: "Severance" }).count(), 0)
  assert.equal(await page.evaluate(() => window.__homeNoReload), true, "page reloaded while a stream ended")
  await page.setViewportSize({ width: 390, height: 844 })
  await capture("stream-ended-390", "The Severance tile leaves without a reload", row("Now playing"))

  // Every More link and title link lands on its screen.
  const landed = []
  const link = (name, label) => row(name).getByRole("link", { name: label, exact: true }).first()
  landed.push(await lands(link("Now playing", "Playing"), "/watching", "Playing"))
  await home()
  landed.push(await lands(link("Plays", "Play stats"), "/stats", "Play stats"))
  await home()
  landed.push(await lands(link("New and trending", "More in Discover"), "/discover", "Discover"))
  await home()
  const history = link("Recently played", "History")
  assert.equal(await history.getAttribute("href"), "/watching#history-heading")
  landed.push(await lands(history, "/watching", "Playing"))
  await home()
  await tiles.first().waitFor({ timeout: 30_000 })
  const arrivalLink = row("Now playing").getByRole("link", { name: "Arrival", exact: true })
  landed.push(await lands(arrivalLink, "/movie/329865"))
  await home()
  const topTitle = watched.locator(".stat", { has: page.getByText("Top title", { exact: true }) }).getByRole("link")
  await topTitle.waitFor()
  const topHref = await topTitle.getAttribute("href")
  landed.push(await lands(topTitle, new URL(topHref, origin).pathname))
  await home()
  landed.push(await lands(trending.getByRole("link", { name: "Severance", exact: true }), "/tv/371980"))
  await home()
  landed.push(await lands(trending.getByRole("link", { name: "Sinners", exact: true }), "/movie/1233413"))
  await home()
  landed.push(await lands(trending.getByRole("link", { name: "Double Infinity", exact: true }), `/artist/${radiohead}`))
  await home()
  const recent = row("Recently played").locator("a.home-card-open").first()
  await recent.waitFor()
  const recentHref = await recent.getAttribute("href")
  landed.push(await lands(recent, new URL(recentHref, origin).pathname))
  console.log(`landed ${JSON.stringify(landed)}`)

  // An empty album lane keeps its reason under the TMDB cards instead of vanishing.
  writeFileSync(path.join(run.scratch, "streams.json"), JSON.stringify({ lidarr, calendar: [], plex: [plexTrack], silo: [arrival] }))
  await home()
  await trending.getByRole("heading", { name: "Severance", level: 3 }).waitFor()
  await trending.getByRole("list", { name: "Discovery notes" }).getByText("No known releases in the Lidarr calendar window.").waitFor()
  assert.equal(await trending.getByRole("heading", { name: "Double Infinity", level: 3 }).count(), 0)
  await capture("empty-album-lane-390", "No albums in the calendar window: the lane's reason stays under the cards", trending)

  const sessionReads = upstream
    .requests()
    .filter(request => request.path === "/silo/api/v2/admin/sessions")
    .map(request => request.at)
  assert.deepEqual(upstream.requests().filter(request => request.method !== "GET"), [], "Home sends no upstream writes")
  console.log(`silo session reads ${sessionReads.length}`)
}
