// SPDX-License-Identifier: GPL-2.0-or-later

import { proxyAuth } from "../scripts/swizzin.mjs"

// Run on a fresh seeded instance with --plex-interval 1s.
export default async function ({ page, origin, appURL, api, upstream, assert, until, navigate, capture }) {
  const server = "a".repeat(32)
  const profile = "b".repeat(32)
  const folder = "c".repeat(32)
  const providers = ["jellyfin", "emby"]
  const snapshots = {}
  let pauseEmby
  for (const kind of providers) {
    const emby = kind === "emby"
    const id = emby ? "9" : "1".repeat(32)
    const name = emby ? "Emby" : "Jellyfin"
    const me = emby ? "/Users/" + profile : "/Users/Me"
    const view = { Id: emby ? "3" : folder, Guid: folder, ServerId: server, Type: "CollectionFolder", Name: name + " library" }
    const item = { Id: id, ServerId: server, RunTimeTicks: 1_000_000_000, Type: "Audio", AlbumArtist: "Quinn", Name: emby ? "Sunrise" : "Midnight" }
    const route = (path, body) => upstream.route("GET /" + kind + path, 200, body)
    route("/System/Info", { Id: server, Version: emby ? "4.10.3.0" : "12.4.0", ProductName: name + " Server" })
    route(me, { Id: profile, ServerId: server, Policy: { IsAdministrator: false, EnableAllFolders: false, EnabledFolders: [folder] } })
    route(emby ? me + "/Views" : "/UserViews", { Items: [view] })
    route("/Items/" + id + "/Ancestors", [view])
    route((emby ? me : "") + "/Items/" + id, item)
    const row = { Id: "session-one", UserId: profile, DeviceId: "one", DeviceName: "Living room", UserName: "Morgan", Client: "Player",
      LastActivityDate: "2026-12-19T05:43:59.7996368Z", LastPlaybackCheckIn: emby ? undefined : "2026-12-19T05:43:59.7996369Z",
      ServerId: server, NowPlayingItem: item, PlayState: { IsPaused: emby, PositionTicks: emby ? 899_999_999 : 900_000_000 } }
    snapshots[kind] = () => route("/Sessions", [{ ...row, NowPlayingItem: null, PlayState: {} }])
    if (emby) pauseEmby = () => route("/Sessions", [row])
    const running = { ...row, PlayState: { IsPaused: false, PositionTicks: 900_000_000 } }
    route("/Sessions", [running, { ...row, UserId: "e".repeat(32), DeviceId: "hidden", UserName: "Invisible" }])
    const body = { kind, name, url: upstream.origin + "/" + kind, credential: (emby ? profile + ":" : "") + "fixture", selectedLibraries: [], uses: { playback: true } }
    const libraries = await api("POST", "/api/connections/libraries", body)
    assert.equal(libraries.status, 200, libraries.text)
    body.selectedLibraries.push(libraries.json[0].id)
    const created = await api("POST", "/api/connections", body)
    assert.equal(created.status, 201, created.text)
  }
  const observed = async () => (await api("GET", "/api/streams")).json.items.filter(row => providers.includes(row.serverKind))
  await until(async () => (await observed()).length === 2, "two visible devices")
  const both = async (label, expected) => {
    for (const width of [390, 1440]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 960 })
      assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), label)
      // Keep the fixed phone tabs below the content in full-page screenshots.
      if (width === 390) await page.setViewportSize({ width, height: await page.evaluate(() => {
        const pane=document.querySelector(".reading-pane")
        return document.documentElement.scrollHeight + pane.scrollHeight - pane.clientHeight
      }) })
      await capture(label + "-" + width, expected)
    }
  }
  await navigate("Playing")
  await page.locator("article.stream-card").filter({ hasText: "Midnight" }).waitFor()
  await page.locator("article.stream-card").filter({ hasText: "Sunrise" }).waitFor()
  await page.getByText(/plays come from selected libraries and the profiles each connection covers/).waitFor()
  await page.getByText(/Emby reports reliable positions only while paused/).waitFor()
  const emby = (await observed()).find(row => row.serverKind === "emby")
  assert.equal(emby.positionSeconds, null)
  await both("observed", "Emby running progress stays unknown even at a server-reported 90%")
  pauseEmby()
  await until(async () => (await observed()).some(row => row.serverKind === "emby" && row.state === "paused"), "Emby paused")
  await page.getByRole("button", { name: "Open stream details for Sunrise, Morgan" }).click()
  const detail = page.getByRole("complementary", { name: "Stream: Sunrise" })
  await detail.getByText("1:29 of 1:40 (89%)", { exact: true }).waitFor()
  await detail.getByText("Saved when first seen").waitFor()
  await both("stream-detail", "A directly observed position below 90% stays below 90%")
  await page.keyboard.press("Escape")
  for (const kind of providers) snapshots[kind]()
  await until(async () => (await observed()).length === 0, "both devices stopped")
  await page.locator("article.stream-card").filter({ hasText: "Midnight" }).waitFor({ state: "hidden" })
  for (const kind of providers) {
    const plays = (await api("GET", "/api/plays?short=show&server=" + kind)).json.items
    assert.equal(plays.length, 1)
    assert.equal(plays[0].source, kind)
    assert.equal(plays[0].completed, kind === "jellyfin")
    await page.getByLabel("Media server", { exact: true }).selectOption(kind)
    const title = kind === "emby" ? "Sunrise" : "Midnight"
    await page.getByRole("button", { name: "Open play of " + title + " by Morgan" }).click()
    await page.getByText(kind === "emby" ? "Observed on Emby" : "Observed on Jellyfin", { exact: true }).waitFor()
    const play = page.locator(".history-item.open")
    const result = play.locator(".history-result")
    await result.getByText(kind === "emby" ? "Seen at 89%" : "Completed", { exact: true }).waitFor()
    if (kind === "emby") {
      await play.getByText("1:29 of 1:40 (89%)").waitFor()
      assert.equal(await play.locator(".completion-note").count(), 0)
    } else {
      await result.getByText("Last seen at 90%", { exact: true }).waitFor()
      await play.locator(".completion-note").getByText("At least 90% progress observed.", { exact: false }).waitFor()
    }
    await both(kind + "-history", "One saved observation remains after stop, with source and threshold result")
  }
  await navigate("Play stats")
  await page.getByText("Emby library Emby", { exact: true }).waitFor()
  await page.getByText("Jellyfin library Jellyfin", { exact: true }).waitFor()
  await both("observed-stats", "Both selected libraries appear in play stats")
  const stats = (await api("GET", "/api/stats/watch?split=server")).json
  assert.equal(stats.plays, 2)
  assert.deepEqual(stats.leaderboards.libraries.map(row => row.serverKind).sort(), ["emby", "jellyfin"])
  const login = { username: "guest", password: "fixture-only-password" }
  const user = await api("POST", "/api/auth/requesters", { ...login, enabled: true, movies: true, tv: false, autoMovies: false, autoTV: false })
  assert.ok([200, 201].includes(user.status), user.text)
  const guest = await page.context().browser().newContext({ ignoreHTTPSErrors: true, ...(origin.startsWith("https:") ? { httpCredentials: { ...proxyAuth, origin } } : {}) })
  try {
    const signed = await guest.request.post(appURL + "/auth/sign-in", { data: login, headers: { Origin: origin } })
    assert.ok(signed.ok())
    for (const path of ["streams", "events", "stats/watch", "plays", "viewers", "people"]) {
      const result = await guest.request.get(appURL + "/api/" + path)
      assert.equal(result.status(), 403, path)
      assert.doesNotMatch(await result.text(), /Morgan|Midnight|Sunrise|Invisible/)
    }
    const privatePage = await guest.newPage()
    await privatePage.goto(appURL + "/watching")
    await privatePage.getByRole("heading", { name: "Search", exact: true }).waitFor()
    assert.doesNotMatch(await privatePage.locator("body").innerText(), /Morgan|Midnight|Sunrise|Jellyfin|Emby|Playing/)
  } finally {
    await guest.close()
  }
}
