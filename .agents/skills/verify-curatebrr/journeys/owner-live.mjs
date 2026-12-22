// SPDX-License-Identifier: GPL-2.0-or-later

import { check, editGroups, saveGroups } from "./settings.mjs"

export default async function ({ page, context, appURL, assert, api, capture, navigate, restart, upstream }) {
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.addInitScript(() => {
    const probe = window.feedProbe = { sources: [], peak: 0, opens: 0, messages: 0 }
    window.EventSource = class extends EventSource {
      constructor(...args) {
        super(...args)
        probe.sources.push(this)
        probe.peak = Math.max(probe.peak, probe.sources.filter(s => s.readyState !== EventSource.CLOSED).length)
        this.addEventListener("open", () => probe.opens++)
        this.addEventListener("message", () => probe.messages++)
      }
    }
  })
  const connected = async total => {
    await page.waitForFunction(() => window.feedProbe.sources.some(s => s.readyState === EventSource.OPEN))
    const counts = await page.evaluate(() => {
      const { sources, peak } = window.feedProbe
      return { total: sources.length, peak, open: sources.filter(s => s.readyState === EventSource.OPEN).length }
    })
    assert.deepEqual(counts, { total, peak: 1, open: 1 })
  }
  const visit = async version => {
    const response = page.waitForResponse(r => r.url().endsWith("/api/groups") && r.ok())
    await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")))
    assert.equal((await (await response).json()).version, version)
  }
  await page.route("**/api/events", route => route.fulfill({ status: 502, body: "Proxy unavailable" }), { times: 1 })
  await page.goto(appURL + "/activity")
  await page.getByText("Live updates disconnected", { exact: true }).waitFor({ state: "attached" })
  await page.waitForFunction(() => window.feedProbe.sources[0].readyState === EventSource.CLOSED)
  await capture("closed", "Activity remains usable after a terminal proxy error")
  const second = await context.newPage()
  await second.setViewportSize({ width: 1280, height: 900 })
  await second.goto(appURL + "/connections")
  const form = await editGroups(second)
  const images = check(form, "TMDB images")
  await images.setChecked(!await images.isChecked())
  const saved = await saveGroups(second, form)
  for (let i = 0; i < 2; i++) {
    await visit(saved.version)
    await connected(2)
  }
  await second.goto(appURL + "/mismatches")
  const dune = second.locator(".mismatch").filter({ hasText: "Dune: Part Two" })
  await dune.getByRole("button", { name: "Refresh now", exact: true }).click()
  const row = page.locator(".activityrow").filter({ hasText: "Dune: Part Two" })
  await row.getByText("Mismatch", { exact: true }).waitFor()
  const messages = await page.evaluate(() => window.feedProbe.messages)
  const changed = page.waitForResponse(r => r.url().includes("/api/ui/activity?") && r.ok())
  const sent = second.waitForResponse(r => r.url().endsWith("/refresh") && r.request().method() === "POST")
  await second.getByRole("dialog").getByRole("button", { name: "Refresh now", exact: true }).click()
  assert.equal((await sent).status(), 202)
  await changed
  await row.getByText("Sent", { exact: true }).waitFor()
  await page.waitForFunction(n => window.feedProbe.messages > n, messages)
  await connected(2)
  await capture("recovered", "A refresh in another tab reached Activity through the replacement stream")
  await restart({ tmdb: true })
  await page.waitForFunction(() => window.feedProbe.opens >= 2)
  await visit(saved.version)
  await connected(2)
  console.log("Activity recovered after 502, delivered a change and survived native reconnect with peak one")
  await second.goto(appURL + "/connections")
  const setRequests = async enabled => {
    const dialog = await editGroups(second)
    await check(dialog, "Requests").setChecked(enabled)
    return saveGroups(second, dialog)
  }
  const movie = { id: 6, tmdbId: 157336, title: "Interstellar", year: 2014, titleSlug: "interstellar", hasFile: true }
  upstream.route("GET /radarr/api/v3/movie/lookup", 200, [movie])
  upstream.route("GET /tmdb/3/movie/157336", 200, { id: movie.tmdbId, title: movie.title, release_date: "2014-11-07" })
  const [record] = (await api("GET", "/api/requests?identity=tmdb:157336")).json
  const bookmark = appURL + "/movie/157336?" + new URLSearchParams({ connectionId: record.connectionId, requestId: record.id })
  const reads = []
  page.on("request", req => {
    const url = new URL(req.url())
    if (url.pathname.startsWith("/api/requests")) reads.push(url)
  })
  const request = page.getByRole("region", { name: "Request", exact: true })
  const noFailure = async () => {
    assert.deepEqual(await page.getByRole("alert").allTextContents(), [])
    assert.equal(await page.getByRole("button", { name: "Try again" }).count(), 0)
  }
  for (const width of [1440, 1280, 768, 390]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
    reads.length = 0
    await page.goto(bookmark)
    await request.waitFor()
    await page.getByRole("heading", { name: "Interstellar", exact: true }).waitFor()
    await connected(1)
    await capture("movie-" + width, "Direct bookmark includes the saved request")
    const start = reads.length
    const paused = await setRequests(false)
    await request.waitFor({ state: "detached" })
    await visit(paused.version)
    await page.getByRole("heading", { name: "Interstellar", exact: true }).waitFor()
    await noFailure()
    await navigate("Activity")
    await page.goBack()
    await page.getByRole("heading", { name: "Interstellar", exact: true }).waitFor()
    assert.equal(await request.count(), 0)
    await noFailure()
    assert.equal(page.url(), bookmark)
    const disabled = reads.slice(start).map(url => url.pathname).filter(path => !["/api/requests/title", "/api/requests/details"].includes(path))
    assert.deepEqual(disabled, [])
    await capture("paused-" + width, "Back retains stored evidence without request controls")
    await setRequests(true)
    await request.waitFor()
    await connected(1)
    const lists = reads.filter(url => url.pathname === "/api/requests")
    const lookups = reads.filter(url => url.pathname === "/api/requests/search")
    assert.ok(lists.length >= 2 && lookups.length >= 2)
    assert.ok(lists.every(url => url.searchParams.get("identity") === "tmdb:157336"))
    assert.ok(lookups.every(url => url.searchParams.get("connectionId") === record.connectionId))
    assert.equal(page.url(), bookmark)
    await capture("resumed-" + width, "The saved request and selected source return without reload")
    console.log({ width, scoped: lists.length, lookups: lookups.length, disabled, peak: 1 })
  }
  await navigate("Search")
  const input = await page.getByLabel("Search titles", { exact: true }).elementHandle()
  await page.getByRole("button", { name: /^More/ }).click()
  const drawer = page.getByRole("dialog", { name: "Navigation" })
  const focused = () => drawer.evaluate(node => node.contains(document.activeElement))
  assert.ok(await focused())
  const settings = await editGroups(second)
  const toggle = check(settings, "TMDB images")
  await toggle.setChecked(!await toggle.isChecked())
  await saveGroups(second, settings)
  await page.waitForFunction(field => !field.isConnected, input)
  assert.ok(await focused(), "Search remounted without stealing focus from the drawer")
  await capture("drawer", "The open navigation drawer retains keyboard focus across a settings save")
  await page.keyboard.press("Escape")
  await drawer.waitFor({ state: "hidden" })
  await second.close()
}
