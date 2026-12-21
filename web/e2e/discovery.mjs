// SPDX-License-Identifier: GPL-2.0-or-later

import assert from "node:assert/strict"

export async function monitorArtistFromAlbumCard({ page, navigate, capture, configure, requests }) {
  const registry = await page.request.get(new URL("/api/connections", page.url()).href)
  const connection = (await registry.json()).find(c => c.kind === "lidarr" && c.name === "Music imports")
  assert.ok(connection)
  for (const variant of [
    "Known unmonitored artist",
    "Already monitored artist",
    "Repeated monitoring action",
    "Write rejected",
  ]) {
    configure(variant)
    await navigate("Search")
    await navigate("Discover")
    await page.reload({ waitUntil: "domcontentloaded" })
    const card = page.getByRole("article").filter({ has: page.getByRole("heading", { name: "Tomorrow", exact: true }) })
    await card.waitFor()
    if (variant === "Known unmonitored artist") {
      const cover = card.getByRole("img", { name: "Tomorrow poster" })
      await cover.scrollIntoViewIfNeeded()
      assert.match(await cover.getAttribute("src"), /^\/api\/music-art\/album\/33333333-3333-4333-8333-333333333333\?/)
      await card.locator(".poster-title").waitFor({ state: "detached" })
      assert.equal(await cover.evaluate(image => image.naturalWidth), 32)
      await capture(
        "upcoming-unmonitored-phone",
        "Upcoming album offers artist monitoring with its release date",
        page.getByRole("region", { name: "Upcoming albums", exact: true })
      )
    }
    const before = requests.length
    if (variant === "Already monitored artist") {
      await card.getByText("Artist monitored", { exact: true }).waitFor()
      assert.equal(await card.getByRole("button", { name: "Monitor artist", exact: true }).count(), 1)
    } else {
      const submitted = page.waitForResponse(
        response => response.url().endsWith("/api/requests") && response.request().method() === "POST"
      )
      await card.getByRole("button", { name: "Monitor artist", exact: true }).click()
      const dialog = page.getByRole("dialog", { name: "Monitor Known artist" })
      await dialog.getByRole("button", { name: "Monitor artist", exact: true }).click()
      const response = await submitted
      const { routeToken } = response.request().postDataJSON()
      assert.ok(routeToken)
      assert.deepEqual(response.request().postDataJSON(), {
        connectionId: connection.id,
        routeToken,
        artistMbid: "22222222-2222-4222-8222-222222222222",
      })
      assert.equal(response.status(), variant === "Write rejected" ? 422 : 200)
      if (variant === "Write rejected") {
        await dialog.getByRole("alert").filter({ hasText: "Monitoring rejected" }).waitFor()
        assert.equal(await card.getByText("Artist monitored", { exact: true }).count(), 0)
      } else await card.getByText("Artist monitored", { exact: true }).waitFor()
      await dialog.getByRole("button", { name: "Close panel" }).click()
      if (variant === "Repeated monitoring action") {
        await navigate("Search")
        await navigate("Discover")
        await card.getByText("Artist monitored", { exact: true }).waitFor()
        assert.equal(await card.getByRole("button", { name: "Monitor artist", exact: true }).count(), 1)
      }
    }
    const writes = requests.slice(before).filter(r => r.method !== "GET" && r.path.startsWith("/lidarr/api/v1/"))
    assert.ok(writes.every(r => ["/lidarr/api/v1/artist/7", "/lidarr/api/v1/command"].includes(r.path)))
    assert.equal(
      writes.filter(r => r.path === "/lidarr/api/v1/artist/7").length,
      variant === "Already monitored artist" ? 0 : 1
    )
    const saved = await page.request.get(new URL("/api/requests", page.url()).href)
    const records = await saved.json()
    assert.ok(records.filter(r => r.kind === "artist").length <= 1, "Repeated monitoring retains one artist request")
    assert.ok(
      records.every(r => r.kind !== "release"),
      "Monitoring never creates an album request"
    )
    await capture(
      `upcoming-${variant.toLowerCase().replaceAll(" ", "-")}-phone`,
      variant,
      page.getByRole("region", { name: "Upcoming albums", exact: true })
    )
    if (variant === "Known unmonitored artist") {
      await page.setViewportSize({ width: 1440, height: 900 })
      await capture(
        "upcoming-monitored-desktop",
        "Upcoming album and status after monitoring at desktop width",
        page.getByRole("region", { name: "Upcoming albums", exact: true })
      )
      await page.setViewportSize({ width: 390, height: 844 })
    }
  }
}

async function openedTitle({ page, name, facts }) {
  const title = page.getByRole("article", { name, exact: true })
  await title.getByRole("heading", { level: 1, name, exact: true }).waitFor()
  for (const line of facts) await title.getByText(line, { exact: true }).waitFor()
  const hero = title.locator(".title-hero img")
  await hero.waitFor()
  await hero.evaluate(image => image.decode())
  const poster = title.getByRole("img", { name: `${name} poster`, exact: true })
  await poster.waitFor()
  await poster.evaluate(image => image.decode())
  assert.equal(await title.locator(".poster-title").count(), 0, "TMDB art replaces the fallback poster")
  await title.getByRole("button", { name: /^Request( options)?$/ }).waitFor()
  await page.getByRole("contentinfo").getByRole("region", { name: "TMDB attribution", exact: true }).waitFor()
  assert.equal(
    await page
      .getByText("This product uses the TMDB API but is not endorsed or certified by TMDB.", { exact: true })
      .count(),
    1
  )
  await title.getByRole("link", { name: "Open in TMDB", exact: true }).waitFor()
  await title.getByRole("link", { name: "Open in IMDb", exact: true }).waitFor()
  for (const logo of await title.locator(".title-providers img").all()) await logo.evaluate(image => image.decode())
}

export async function presentTMDBAttribution({ page, navigate, capture, provision, key, until }) {
  const requests = []
  const responses = []
  const onRequest = request => {
    requests.push(JSON.stringify({ url: request.url(), headers: request.headers(), body: request.postData() }))
  }
  const onResponse = response => {
    const type = response.headers()["content-type"] || ""
    if (!/json|javascript|text\/html|text\/css|svg/.test(type)) return
    responses.push(readResponse(response))
  }
  async function readResponse(response) {
    try {
      const body = await response.text()
      return { body, headers: JSON.stringify(response.headers()) }
    } catch (error) {
      return { error: String(error) }
    }
  }
  page.on("request", onRequest)
  page.on("response", onResponse)
  const notice = "This product uses the TMDB API but is not endorsed or certified by TMDB."
  for (const variant of [
    "Application credential missing",
    "Discovery",
    "Account footer",
    "Browser requests",
    "Browser responses",
  ]) {
    if (variant === "Application credential missing") {
      await navigate("Discover")
      await page.getByRole("heading", { name: "Upcoming albums", exact: true }).waitFor()
      assert.equal(await page.getByText(/Discovery unavailable/).count(), 0)
      await capture("discovery-missing-key-phone", "Lidarr discovery works independently without a TMDB key")
      await navigate("Search")
      await page.getByLabel("Search titles", { exact: true }).fill("Moon")
      await page.getByRole("button", { name: "Search", exact: true }).click()
      await page.getByRole("link", { name: "View movie: Moon", exact: true }).click()
      const title = page.getByRole("article", { name: "Moon", exact: true })
      assert.equal(await title.getByText("TMDB details unavailable.", { exact: true }).count(), 0)
      await title.getByRole("button", { name: /^Request( options)?$/ }).click()
      const dialog = page.getByRole("dialog", { name: "Request Moon", exact: true })
      const requestMovie = dialog.getByRole("button", { name: "Request movie", exact: true })
      await requestMovie.waitFor()
      await dialog.getByLabel("Quality profile", { exact: true }).selectOption({ index: 1 })
      await dialog.getByLabel("Root folder", { exact: true }).selectOption({ index: 1 })
      assert.equal(await requestMovie.isEnabled(), true, "Request is ready without TMDB")
      await dialog.getByRole("button", { name: "Close panel", exact: true }).click()
      assert.equal(await title.locator(".title-hero").count(), 0, "No backdrop without TMDB")
      await title.getByText("An astronaut nears the end of his time working alone on the Moon.").waitFor()
      for (const width of [390, 1440]) {
        await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
        await capture(`title-movie-no-tmdb-${width}`, "Movie page renders from the Radarr lookup alone and can request")
      }
      await page.setViewportSize({ width: 390, height: 844 })
      await provision()
      await navigate("Connections")
      await page.getByRole("button", { name: "Manage groups" }).click()
      const settings = page.getByRole("dialog", { name: "Groups and sources" })
      await settings.getByRole("checkbox", { name: "TMDB API", exact: true }).check()
      await settings.getByRole("button", { name: "Save changes" }).click()
      await settings.waitFor({ state: "hidden" })
    }
    if (variant === "Discovery" || variant === "Account footer") {
      await navigate(variant === "Discovery" ? "Discover" : "Account")
      await page.getByRole("contentinfo").getByText(notice, { exact: true }).waitFor()
      assert.equal(await page.getByText(notice, { exact: true }).count(), 1)
      const logo = page.getByRole("img", { name: "TMDB", exact: true })
      await logo.waitFor()
      assert.equal(await logo.evaluate(image => image.complete && image.naturalWidth > 0), true)
      assert.equal(await logo.locator("..").getAttribute("href"), "https://www.themoviedb.org")
      if (variant === "Discovery") {
        for (const row of ["Trending movies", "Trending TV", "Upcoming movies"])
          await page.getByRole("heading", { name: row, exact: true }).waitFor()
        const unmapped = page.getByRole("article").filter({
          has: page.getByRole("heading", { name: "Unmapped series", exact: true }),
        })
        await unmapped
          .getByText("TVDB mapping unavailable; this title cannot yet be requested through Sonarr", { exact: true })
          .waitFor()
        assert.equal(await unmapped.getByRole("link").count(), 0, "Unmapped TV card has no title link")
        await capture("discover-unmapped-tv-phone", "Unmapped TV card stays unlinked and explains why", unmapped)
        const moon = page
          .getByRole("article")
          .filter({ has: page.getByRole("heading", { name: "Moon", exact: true }) })
          .first()
        const poster = moon.getByRole("img", { name: "Moon poster", exact: true })
        await poster.waitFor()
        await poster.evaluate(image => image.decode())
        assert.equal(await moon.locator(".poster-title").count(), 0, "TMDB art replaces the fallback poster")
        await capture("discover-grid-phone", "Discover stays a grid of posters")
        await moon.getByRole("link", { name: "View movie: Moon", exact: true }).click()
        await page.waitForURL(url => url.pathname === "/movie/17431")
        await openedTitle({
          page,
          name: "Moon",
          facts: ["2009 · 1h 37m · Science Fiction, Drama", "TMDB 76% · Released"],
        })
        assert.equal(await page.getByRole("link", { name: "Open in TVDB", exact: true }).count(), 0)
        for (const width of [390, 1440]) {
          await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
          await page.evaluate(() => {
            window.scrollTo(0, 0)
            document.querySelector(".reading-pane")?.scrollTo(0, 0)
          })
          await capture(
            `title-movie-${width}`,
            "Movie page with backdrop, poster, TMDB facts, Request button and attribution"
          )
        }
        await page.setViewportSize({ width: 390, height: 844 })
        await page.goBack()
        await page.getByRole("heading", { name: "Trending TV", exact: true }).waitFor()
        const tvCard = page.getByRole("link", { name: "View TV: Signal lost", exact: true })
        await tvCard.evaluate(card => card.scrollIntoView({ block: "start" }))
        const beforeOpen = await page.evaluate(
          () => scrollY + (document.querySelector(".reading-pane")?.scrollTop ?? 0)
        )
        assert.ok(beforeOpen > 0, "Open the TV title after scrolling Discover")
        await tvCard.click()
        await page.waitForURL(url => url.pathname === "/tv/1234")
        await openedTitle({
          page,
          name: "Signal lost",
          facts: ["2024 · 52m · 3 seasons · Mystery, Sci-Fi & Fantasy", "TMDB 81% · Returning Series"],
        })
        assert.equal(
          await page.getByRole("link", { name: "Open in TVDB", exact: true }).getAttribute("href"),
          "https://thetvdb.com/dereferrer/series/1234"
        )
        await page.getByRole("button", { name: /^Request( options)?$/ }).click()
        const tv = page.getByRole("dialog", { name: "Request Signal lost", exact: true })
        for (const season of ["Season 1", "Season 2", "Season 3"])
          await tv.getByRole("switch", { name: season, exact: true }).waitFor()
        for (const width of [390, 1440]) {
          await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
          await page.evaluate(() => {
            window.scrollTo(0, 0)
            document.querySelector(".reading-pane")?.scrollTo(0, 0)
          })
          await capture(`title-tv-${width}`, "TV page with backdrop, seasons and the request form")
        }
        await page.setViewportSize({ width: 390, height: 844 })
        await tv.getByRole("button", { name: "Close panel", exact: true }).click()
        await page.goBack()
        await tvCard.waitFor()
        await until(
          async () =>
            Math.abs(
              (await page.evaluate(() => scrollY + (document.querySelector(".reading-pane")?.scrollTop ?? 0))) -
                beforeOpen
            ) <= 2,
          "Back returns Discover to the same scroll position"
        )
        await capture(
          "discover-back-restored-phone",
          "Back from a title page returns to the same place in Discover",
          undefined,
          false
        )
        const beforeRequest = page.url()
        await moon.getByRole("button", { name: /^Request( options)?$/ }).click()
        const dialog = page.getByRole("dialog", { name: "Request Moon", exact: true })
        await dialog.getByRole("button", { name: "Request movie", exact: true }).waitFor()
        assert.equal(page.url(), beforeRequest, "Discover Request opens a popup without navigation")
        assert.equal(await dialog.getByLabel("Quality profile", { exact: true }).inputValue(), "4")
        assert.equal(await dialog.getByLabel("Root folder", { exact: true }).inputValue(), "/movies")
        assert.equal(await dialog.getByRole("button", { name: "Request movie", exact: true }).isEnabled(), true)
        for (const width of [390, 1440]) {
          await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
          await page.evaluate(() => {
            window.scrollTo(0, 0)
            document.querySelector(".reading-pane")?.scrollTo(0, 0)
          })
          await capture(
            `discover-request-popup-${width}`,
            "Request popup opens over Discover with saved defaults and without navigation",
            undefined,
            false
          )
        }
        await page.setViewportSize({ width: 390, height: 844 })
        await dialog.press("Escape")
        await moon.waitFor()
      } else {
        await page.getByRole("heading", { name: "Account", exact: true }).waitFor()
        await page.getByRole("contentinfo").scrollIntoViewIfNeeded()
      }
      await capture(
        `tmdb-${variant.toLowerCase().replaceAll(" ", "-")}-phone`,
        `${variant} shows the approved TMDB logo, link and required notice`
      )
      await page.setViewportSize({ width: 1440, height: 900 })
      await capture(
        `tmdb-${variant.toLowerCase().replaceAll(" ", "-")}-desktop`,
        `${variant} remains readable on desktop`
      )
      await page.setViewportSize({ width: 390, height: 844 })
    }
    if (variant === "Browser requests") {
      assert.ok(requests.length > 0)
      assert.ok(
        requests.every(request => !request.includes(key)),
        "TMDB credential absent from browser requests"
      )
    }
    if (variant === "Browser responses") {
      const results = await Promise.all(responses)
      assert.ok(results.length > 0)
      assert.ok(
        results.every(response => !response.error),
        "All inspected response bodies are readable"
      )
      assert.ok(
        results.every(response => !response.body.includes(key) && !response.headers.includes(key)),
        "TMDB credential absent from browser responses"
      )
    }
  }
  page.off("request", onRequest)
  page.off("response", onResponse)
}

export async function retainRequestConnection({ page, navigate, capture, until, upstreamOrigin }) {
  const origin = new URL(page.url()).origin
  const created = await page.request.post(`${origin}/api/connections`, {
    data: {
      kind: "radarr",
      name: "Radarr second",
      uses: { requests: true },
      url: `${upstreamOrigin}/radarr-second`,
      credential: "fixture-second-radarr",
    },
  })
  assert.equal(created.status(), 201)
  const second = await created.json()
  const defaults = await page.request.put(`${origin}/api/requests/defaults?connectionId=${second.id}`, {
    data: { qualityProfileId: 7, rootFolderPath: "/movies/override" },
  })
  assert.equal(defaults.status(), 200)
  await navigate("Search")
  await page.reload({ waitUntil: "domcontentloaded" })
  const registry = await page.request.get(`${origin}/api/connections`)
  const first = (await registry.json()).find(connection => connection.name === "Radarr")
  assert.ok(first)
  await page.getByRole("combobox", { name: /^Radarr connection/ }).selectOption(first.id)
  await page.getByLabel("Search titles", { exact: true }).fill("The quiet earth")
  await page.getByRole("button", { name: "Search", exact: true }).click()
  await page.getByRole("link", { name: "View movie: The quiet earth", exact: true }).click()
  await page.getByRole("button", { name: /^Request( options)?$/ }).click()
  const dialog = page.getByRole("dialog", { name: "Request The quiet earth", exact: true })
  await dialog.locator("strong").filter({ hasText: first.name }).waitFor()
  assert.equal(await dialog.getByRole("combobox", { name: /^Radarr connection/ }).inputValue(), "")
  await dialog.getByRole("combobox", { name: /^Radarr connection/ }).selectOption(second.id)
  await until(
    () => new URL(page.url()).searchParams.get("connectionId") === second.id,
    "Title URL keeps the popup connection choice"
  )
  await until(
    async () => (await dialog.getByLabel("Quality profile", { exact: true }).inputValue()) === "7",
    "Second Radarr profile selected"
  )
  assert.equal(await dialog.getByLabel("Root folder", { exact: true }).inputValue(), "/movies/override")
  await capture("request-second-radarr-phone", "Popup switches to the second Radarr defaults")
  await dialog.getByRole("button", { name: "Confirm destination", exact: true }).click()
  await dialog.getByRole("button", { name: "Request movie", exact: true }).click()
  const saved = dialog.getByRole("link", { name: "Open saved request", exact: true })
  await saved.waitFor()
  assert.equal(new URL(page.url()).searchParams.get("connectionId"), second.id)
  const requestID = new URL(await saved.getAttribute("href"), origin).searchParams.get("requestId")
  const record = await page.request.get(`${origin}/api/requests/${requestID}`)
  assert.equal((await record.json()).connectionId, second.id)
  await saved.click()
  await page.waitForURL(url => url.pathname === "/movie/20002" && url.searchParams.get("connectionId") === second.id)
  await page.getByRole("region", { name: "Request", exact: true }).waitFor()
  assert.equal(await dialog.count(), 0, "Opening the saved request closes the popup")
  await page.goBack()
  await page.waitForURL(url => url.pathname === "/movie/20002" && url.searchParams.get("connectionId") === second.id)
  await page.getByRole("button", { name: /^Request( options)?$/ }).click()
  await dialog.getByRole("link", { name: "Open saved request", exact: true }).waitFor()
  await dialog.locator("strong").filter({ hasText: second.name }).waitFor()
  await capture("request-second-radarr-back-phone", "Back retains the second Radarr and its saved request")
  await dialog.getByRole("button", { name: "Close panel", exact: true }).click()
  assert.equal((await page.request.delete(`${origin}/api/connections/${second.id}`)).status(), 204)
}
