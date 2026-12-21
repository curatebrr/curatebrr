// SPDX-License-Identifier: GPL-2.0-or-later

import { readFileSync, writeFileSync } from "node:fs"
import path from "node:path"

// Run `fixture watching` first. The journey scripts the stub's Plex and Silo
// sessions through streams.json and proves the page follows them without a reload.
export default async function ({ page, origin, navigate, capture, api, upstream, assert, until }) {
  const run = JSON.parse(readFileSync(path.resolve(".evidence/verify/instance.json"), "utf8"))
  const radiohead = "a74b1b7f-71a5-4011-9441-d0b5e4122711"
  // Lidarr's library names the artist track plays carry; curatebrr reads it once per ten minutes.
  const lidarr = [{ artistName: "Radiohead", foreignArtistId: radiohead }]
  const script = value => writeFileSync(path.join(run.scratch, "streams.json"), JSON.stringify({ lidarr, ...value }))
  const now = () => new Date().toISOString()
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
    updated_at: now(),
    position_seconds: 1864,
    is_paused: false,
    client_ip: "192.168.1.20",
    stream_location: "local",
    client_name: "Infuse",
    device_platform: "tvOS",
    ...extra,
  })
  const plex = (key, extra) => ({
    sessionKey: key,
    ratingKey: `live-${key}`,
    guid: `plex://movie/live-${key}`,
    Guid: [{ id: "tmdb://693134" }],
    type: "movie",
    title: "Dune: Part Two",
    duration: 9_960_000,
    viewOffset: 3_700_000,
    User: { id: "1", title: "Soren" },
    Session: { id: `live-${key}`, location: "wan" },
    Player: { state: "playing", title: "Chrome", product: "Plex Web", platform: "Chrome", address: "203.0.113.24", local: false },
    TranscodeSession: { videoDecision: "transcode", audioDecision: "copy" },
    ...extra,
  })
  const cards = page.locator("article.stream-card")
  // A locator taller than the viewport would stamp the fixed bars across its middle,
  // so element captures get a viewport tall enough to hold the element.
  const both = async (label, expected, locator) => {
    for (const width of [390, 1440]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 1000 })
      if (locator) {
        const box = await locator.boundingBox()
        await page.setViewportSize({ width, height: Math.max(844, Math.ceil((box?.y ?? 0) + (box?.height ?? 0)) + 120) })
      }
      await capture(`${label}-${width}`, expected, locator)
    }
  }

  script({ plex: [], silo: [] })
  await navigate("Playing")
  await page.evaluate(() => {
    window.__watchingNoReload = true
  })
  const quiet = page.getByText("Nothing is playing on Plex or Silo. Streams show here as they start.")
  await quiet.waitFor({ timeout: 60_000 })
  // The newest seeded play may fall on yesterday's date just after midnight, so wait for any day.
  await page.getByRole("region", { name: /^History/ }).getByRole("heading", { level: 3 }).first().waitFor()
  await both("zero-streams", "No streams: a quiet line above History with the latest plays grouped by day")

  script({ plex: [], silo: [silo("mara-1")] })
  const card = cards.filter({ hasText: "Severance" })
  await card.waitFor({ timeout: 30_000 })
  await card.getByText("Playing", { exact: true }).waitFor()
  await both("one-stream", "One Silo stream arrives without a reload: Severance S2 · E7, playing, direct play, local")

  const openStream = card.locator(".stream-open")
  for (let tab = 0; tab < 40; tab++) {
    await page.keyboard.press("Tab")
    if (await openStream.evaluate(button => button === document.activeElement)) break
  }
  assert.ok(await openStream.isVisible() && await openStream.isEnabled(), "stream details is available")
  assert.ok(await openStream.evaluate(button => button === document.activeElement), "Tab reaches stream details")
  assert.ok(await openStream.evaluate(button => {
    const style = getComputedStyle(button)
    const width = Number.parseFloat(style.outlineWidth)
    const paint = document.createElement("canvas").getContext("2d")
    paint.fillStyle = style.outlineColor
    paint.fillRect(0, 0, 1, 1)
    const alpha = paint.getImageData(0, 0, 1, 1).data[3]
    return button.matches(":focus-visible") && alpha > 0 && width > 0 && width + Number.parseFloat(style.outlineOffset) <= 0
  }), "keyboard focus ring is inside the clipped stream card")
  await capture("keyboard-stream", "Visible focus around the whole stream card", card)

  script({ plex: [], silo: [silo("mara-1", { is_paused: true, position_seconds: 1900 })] })
  await card.getByText("Paused", { exact: true }).waitFor({ timeout: 30_000 })
  await page.setViewportSize({ width: 390, height: 844 })
  const selected = page.locator(".topbar a[aria-current=page]")
  await page.getByRole("link", { name: "Open play history" }).click()
  await until(async () => await selected.count() === 1 && await selected.getAttribute("aria-label") === "Open play history", "History alone is current")
  await until(async () => page.evaluate(() => document.querySelector("#history-heading").getBoundingClientRect().top >= document.querySelector(".topbar").getBoundingClientRect().bottom && document.activeElement.id === "history-heading"), "History is visible and focused below the header")
  await page.getByRole("link", { name: "View current streams" }).click()
  await until(async () => await selected.count() === 1 && await selected.getAttribute("aria-label") === "View current streams" && await card.evaluate(el => el.getBoundingClientRect().bottom <= window.innerHeight), "Playing alone is current and returns to the stream")
  await capture("paused-390", "The same stream turns Paused without a reload", card)
  await openStream.click()
  await page.locator(".stream-detail").waitFor()
  await page.getByRole("link", { name: "Open play history" }).click()
  await page.locator("#history-heading:focus").waitFor()
  assert.equal(await page.locator(".stream-detail").count(), 0, "History replaces the stream on small screens")

  await page.getByRole("link", { name: "View current streams" }).click()
  await openStream.click()
  await page.locator(".stream-detail:focus").waitFor()
  script({ plex: [], silo: [] })
  await quiet.waitFor({ timeout: 30_000 })
  assert.equal(await page.evaluate(() => window.__watchingNoReload), true, "page reloaded during the stream changes")
  assert.equal(await page.getByText(/^0 streams/).count(), 0, "the quiet line stands alone")
  const notice = page.getByRole("status").filter({ hasText: "no longer listed" })
  await until(async () => !(new URL(page.url()).searchParams.has("stream")) && await notice.evaluate(el => el === document.activeElement), "the lost selection clears and focus lands on its notice")
  await notice.getByRole("button", { name: "Dismiss" }).click()
  await page.locator("#streaming-now:focus").waitFor()
  await both("gone", "The stream leaves and the quiet line returns, still without a reload")

  script({
    plex: [
      plex("11"),
      plex("12", {
        ratingKey: "live-track",
        guid: "plex://track/live",
        Guid: [],
        type: "track",
        title: "Reckoner",
        grandparentTitle: "Radiohead",
        duration: 290_000,
        viewOffset: 120_000,
        User: { id: "77", title: "Guest" },
        Session: { id: "live-12", location: "lan" },
        Player: { state: "paused", title: "Plexamp", product: "Plexamp", platform: "Android", address: "192.168.1.31", local: true },
        TranscodeSession: undefined,
      }),
      plex("13", {
        ratingKey: "live-bear",
        guid: "plex://episode/live-bear",
        Guid: [{ id: "tvdb://9001" }],
        type: "episode",
        title: "Tomorrow",
        grandparentTitle: "The Bear",
        grandparentRatingKey: "live-bear-show",
        seriesGuid: [{ id: "tvdb://403245" }],
        parentIndex: 3,
        index: 1,
        duration: 2_100_000,
        viewOffset: 600_000,
        User: { id: "42", title: "Mara" },
        Session: { id: "live-13", location: "lan" },
        Player: { state: "buffering", title: "Living Room", product: "Plex for Apple TV", platform: "tvOS", address: "192.168.1.22", local: true },
        TranscodeSession: { videoDecision: "copy", audioDecision: "transcode" },
      }),
    ],
    silo: [
      silo("mara-1"),
      silo("soren-1", {
        user_id: "u-soren",
        profile_id: "p-soren",
        profile_name: "Soren",
        media_item_id: "movie-tmdb-329865",
        media_title: "Arrival",
        media_type: "movie",
        series_title: "",
        season_number: null,
        episode_number: null,
        file_duration: 6960,
        position_seconds: 5100,
        play_method: "transcode",
        effective_play_method: "transcode",
        stream_location: "remote",
        client_ip: "198.51.100.7",
        client_name: "Silo Web",
        device_platform: "Firefox",
        started_at: ago(90),
      }),
      silo("guest-1", {
        user_id: "u-guest",
        profile_id: "p-guest",
        profile_name: "Guest",
        media_item_id: "",
        media_title: "Home video",
        media_type: "other",
        series_title: "",
        season_number: null,
        episode_number: null,
        file_duration: null,
        position_seconds: null,
        is_paused: null,
        play_method: "",
        effective_play_method: "",
        stream_location: "",
        client_ip: "",
        client_name: "",
        device_platform: "",
        started_at: ago(4),
      }),
    ],
  })
  await until(async () => (await cards.count()) === 6, "six streams", 60_000)
  await page.getByRole("link", { name: "Playing, 6 streams now" }).first().waitFor()
  const listed = (await api("GET", "/api/streams")).json
  assert.equal(listed.count, 6)
  assert.deepEqual(
    listed.servers.map(server => [server.kind, server.available, server.count]).sort(),
    [
      ["plex", true, 3],
      ["silo", true, 3],
    ]
  )
  const guest = listed.items.find(stream => stream.title === "Home video")
  for (const field of ["state", "positionSeconds", "durationSeconds", "playMethod", "player", "streamLocation"])
    assert.equal(guest[field], null, `guest ${field} should be null`)
  await both("six-streams", "Six streams from Plex and Silo, oldest first; unreported fields read Unknown, never 0")
  const reckoner = cards.filter({ hasText: "Reckoner" })
  assert.equal(await reckoner.locator(".stream-title").innerText(), "Reckoner", "a track is titled by the track")
  const artistLink = reckoner.locator(".stream-sub").getByRole("link", { name: "Radiohead", exact: true })
  assert.equal(await artistLink.getAttribute("href"), `/artist/${radiohead}`)
  assert.equal(await page.evaluate(() => window.__watchingNoReload), true)
  const bear = cards.filter({ hasText: "The Bear" })
  await bear.getByText("Buffering", { exact: true }).waitFor()
  await both("buffering", "A buffering stream: its own state label and bar tone", bear)

  // Live updates lost: the first events connection opens and ends, and every reconnect fails.
  let eventsServed = false
  await page.route("**/api/events", route => {
    if (eventsServed) return route.abort()
    eventsServed = true
    return route.fulfill({ status: 200, headers: { "Content-Type": "text/event-stream" }, body: "data: {}\n\n" })
  })
  await page.reload()
  await page.locator(".streaming-now.stale").waitFor({ timeout: 30_000 })
  await page.getByText(/^As of /).waitFor()
  await page.getByText(/Live updates lost at/).waitFor()
  await both("stale", "Live updates lost: the cards dim, the count reads As of the loss, and the notice offers a reload")
  await page.unroute("**/api/events")
  await page.reload()
  await until(async () => (await cards.count()) === 6 && (await page.locator(".streaming-now.stale").count()) === 0, "live again")

  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.getByRole("button", { name: "Open stream details for Arrival, Soren" }).click()
  const detail = page.getByRole("complementary", { name: "Stream: Arrival" })
  await detail.waitFor()
  const arrival = page.getByRole("button", { name: "Open stream details for Arrival, Soren" })
  for (const close of [() => page.goBack(), () => page.keyboard.press("Escape")]) {
    await close()
    await detail.waitFor({ state: "hidden" })
    await until(() => arrival.evaluate(button => button === document.activeElement), "focus returns to the stream")
    await arrival.click()
    await detail.waitFor()
  }
  await capture("detail-1440", "Stream detail beside the page: transcode, remote, Silo, recorded by Silo")
  await detail.getByRole("button", { name: "Plays by Soren" }).click()
  await until(async () => new URL(page.url()).searchParams.has("viewer"), "viewer filter in the URL")
  const viewer = Number(new URL(page.url()).searchParams.get("viewer"))
  const history = page.getByRole("region", { name: /^History/ })
  // Loading skeletons share the row class; wait until History shows exactly the plays the API returns.
  const rows = history.locator(".history-row:not(.skeleton)")
  const settled = async (query, label) => {
    const result = (await api("GET", `/api/plays?${query}&limit=500`)).json
    await until(async () => (await history.locator(".history-row.skeleton").count()) === 0 && (await rows.count()) === Math.min(result.items.length, 50), label)
    return result
  }
  const byViewer = await settled(`viewer=${viewer}`, "History by viewer")
  assert(byViewer.items.length > 0)
  assert(byViewer.items.every(item => item.viewerName === "Soren"))
  for (const text of await rows.allInnerTexts()) assert(text.includes("Soren"), `row not by Soren: ${text}`)
  await both("history-viewer", "History filtered to one viewer from the stream detail's Plays by Soren", history)
  await rows.first().getByRole("button", { name: /^Open play of / }).click()
  const openRow = history.locator(".history-item.open")
  await openRow.locator(".history-body").waitFor()
  await both("history-row-open", "An open History row: media server, paused, stopped at, player, platform, location, recorded by", openRow)
  await openRow.getByRole("button", { name: /^Close play of / }).click()

  await page.goto(`${origin}/watching?title=series:371980`)
  await history.getByText("Only Severance", { exact: true }).waitFor()
  const byTitle = await settled("title=series:371980", "History by series")
  assert(byTitle.items.length > 0)
  assert(byTitle.items.every(item => item.tvdbId === 371980 && item.mediaType === "episode"))
  for (const text of await rows.allInnerTexts()) assert(text.includes("Severance"), `row not Severance: ${text}`)
  await both("history-title", "History filtered to one title: only Severance episode plays, with an Only Severance chip", history)

  await page.setViewportSize({ width: 390, height: 844 })
  await history.getByRole("button", { name: "Filters, 1 active" }).waitFor()
  await rows.first().getByRole("button", { name: /^Open play of / }).click()
  await openRow.getByRole("link", { name: "Open title page" }).click()
  await page.waitForURL(url => url.pathname === "/tv/371980")
  await page.goBack()
  await openRow.getByRole("link", { name: "Open title page" }).waitFor()
  assert.equal(new URL(page.url()).searchParams.get("title"), "series:371980")
  await capture("history-back-390", "Back restores both the title filter and the expanded episode", openRow)

  await page.goto(`${origin}/watching?title=artist:${radiohead}`)
  await history.getByText("Only Radiohead", { exact: true }).waitFor()
  const byArtist = await settled(`title=artist:${radiohead}`, "History by artist")
  assert(byArtist.items.length > 0)
  assert(byArtist.items.every(item => item.mediaType === "track" && item.seriesTitle === "Radiohead" && item.artistId === radiohead))
  for (const text of await rows.allInnerTexts()) assert(text.includes("Radiohead"), `row not Radiohead: ${text}`)
  assert.equal(await rows.first().locator(".history-title").innerText(), byArtist.items[0].title, "a track play is titled by the track")
  await both("history-artist", "History filtered to one artist: only Radiohead track plays, each linked to the artist page", history)

  script({ plex: [], silo: [], siloDown: true })
  await page.getByText(/Silo did not answer at/).waitFor({ timeout: 30_000 })
  await page.getByRole("link", { name: "Playing, stream count unknown" }).first().waitFor()
  await both("silo-down", "Silo does not answer: an amber notice and an unknown count, never zero streams")

  const sessionReads = upstream.requests().filter(request => request.path === "/silo/api/v2/admin/sessions")
  assert(sessionReads.length > 0)
}
