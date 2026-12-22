// SPDX-License-Identifier: GPL-2.0-or-later

export default async function ({ page, context, api, upstream, appURL, restart, assert, capture }) {
  const read = async () => (await api("GET", "/api/groups")).json
  const { settings, kinds, version } = await read()
  for (const [group, choice] of Object.entries(settings.groups)) choice.enabled = group === "requests"
  for (const [id, uses] of Object.entries(settings.connections)) {
    for (const use in uses) uses[use] = use === "requests" && kinds[id] === "radarr"
  }
  for (const source in settings.sources) settings.sources[source] = ["tmdbApi", "tmdbImages"].includes(source)
  const saved = await api("PUT", "/api/groups", { settings, version })
  assert.equal(saved.status, 200)
  assert.equal((await api("PUT", "/api/groups", { settings, version })).status, 409)
  const second = await context.newPage()
  await second.addInitScript(() => { window.EventSource = undefined })
  const tabs = [page, second]
  await page.addInitScript(() => {
    window.streams = 0
    window.EventSource = class extends EventSource {
      constructor(...args) {
        super(...args)
        window.streams++
      }
    }
  })
  const traffic = [[], []]
  const heading = (tab, name) => tab.getByRole("heading", { level: 1, name, exact: true }).waitFor()
  const posters = tab => tab.locator('img[src*="image.tmdb.org"]').first().waitFor()
  const visit = tab => tab.evaluate(() => document.dispatchEvent(new Event("visibilitychange")))
  for (const [i, tab] of tabs.entries()) {
    await tab.setViewportSize({ width: i ? 1280 : 1440, height: 900 })
    tab.on("request", r => traffic[i].push(new URL(r.url())))
    await tab.goto(appURL + "/")
    await heading(tab, "Discover")
    await posters(tab)
  }
  await capture("configured", "Only Radarr selected, Discover has posters")
  for (const enabled of [false, true]) {
    for (const log of traffic) log.length = 0
    const start = upstream.requests().length
    await restart({ tmdb: enabled })
    const fresh = await read()
    assert.equal(fresh.version, saved.json.version)
    assert.equal(fresh.resolved.videoDiscovery, enabled)
    await visit(second)
    for (const tab of tabs) {
      await heading(tab, "Search")
      const discover = tab.getByRole("navigation", { name: "Workspace navigation" }).getByRole("link", { name: "Discover" })
      await discover.waitFor({ state: enabled ? "visible" : "detached" })
    }
    assert.equal(await page.evaluate(() => window.streams), 1)
    assert.ok(traffic[0].some(u => u.pathname === "/api/events"))
    assert.ok(!traffic[1].some(u => u.pathname === "/api/events"))
    assert.ok(traffic.every(log => log.some(u => u.pathname === "/api/groups")))
    if (!enabled) await capture("removed", "Both open tabs moved to Search without TMDB")
    console.log("open tabs", { enabled, calls: traffic.map(log => log.map(u => u.pathname)) })
    if (enabled) {
      for (const tab of tabs) {
        await tab.goto(appURL + "/")
        await heading(tab, "Discover")
        await posters(tab)
      }
      await capture("restored", "Discover and artwork return with the key")
    }
    const paths = upstream.requests().slice(start).map(r => r.path)
    console.log("provider traffic", { enabled, paths })
    assert.deepEqual(paths.filter(path => !path.startsWith("/radarr/") && !path.startsWith("/tmdb/")), [])
    assert.equal(paths.some(path => path.startsWith("/tmdb/")), enabled)
    for (const log of traffic) {
      assert.deepEqual(log.filter(u => u.origin !== appURL && u.hostname !== "image.tmdb.org"), [])
      assert.equal(log.some(u => u.hostname === "image.tmdb.org"), enabled)
      assert.equal(log.some(u => u.pathname === "/api/discover"), enabled)
    }
  }
  await second.close()
  upstream.route("GET /tmdb/*", 503, {})
  await restart({ tmdb: true })
  await page.goto(appURL + "/")
  await heading(page, "Discover")
  await page.getByRole("heading", { name: /Discovery unavailable/ }).waitFor()
  assert.equal((await read()).resolved.videoDiscovery, true)
  await capture("outage", "A provider outage leaves Discover configured")
  upstream.clearRoutes()
  await page.route("**/api/groups", route => route.fulfill({ status: 503 }), { times: 1 })
  await visit(page)
  await page.getByRole("button", { name: /Settings unavailable/ }).waitFor()
  await capture("unavailable", "Owner reads stop until settings are available")
  await page.evaluate(() => window.dispatchEvent(new Event("online")))
  await heading(page, "Discover")
  for (const width of [768, 390]) {
    await page.setViewportSize({ width, height: 844 })
    await posters(page)
    await capture("recovered-" + width, "Discover recovers after the settings read succeeds")
  }
}
