// SPDX-License-Identifier: GPL-2.0-or-later

export default async function ({ page, api, appURL, assert, wait, capture, navigate, upstream }) {
  const fixture = process.env.GROUP_FIXTURE ?? "both"
  if (fixture !== "none") await navigate("Connections")
  await page.goto("about:blank")
  const requests = upstream.requests().length
  const saved = (await api("GET", "/api/connections")).json
  const kinds = fixture === "both" ? ["radarr", "silo"] : fixture === "none" ? [] : [fixture]
  assert.deepEqual(saved.map(c => c.kind).sort(), kinds)
  const read = async () => {
    const result = await api("GET", "/api/groups")
    assert.equal(result.status, 200)
    return result.json
  }
  const before = await read()
  assert.equal(before.origin, process.env.GROUP_ORIGIN ?? "existing")
  assert.equal(before.active, true)
  assert.equal(before.chosen, true)
  assert.equal(before.settings.sources.tmdbApi, true)
  const proposed = structuredClone(before.settings)
  for (const mask of [0, 1, 2, 3, 4, 5, 6, 7]) {
    for (const [bit, name] of ["requests", "playback", "refreshes"].entries()) {
      proposed.groups[name].enabled = Boolean(mask & (1 << bit))
    }
    const preview = await api("POST", "/api/groups/preview", proposed)
    assert.equal(preview.status, 200)
    const state = (bit, ready) => !(mask & bit) ? "off" : ready ? "ready" : "needsSetup"
    const groups = preview.json.resolved.groups
    assert.equal(groups.requests.state, state(1, kinds.includes("radarr")))
    assert.equal(groups.playback.state, state(2, kinds.includes("silo")))
    assert.equal(groups.refreshes.state, state(4, fixture === "both"))
  }
  assert.deepEqual(await read(), before)
  assert.deepEqual(upstream.requests().slice(requests), [], "preview must not reach upstreams")

  assert.equal(before.setupPending,false)
  const expected = ["/api/auth/me"]
  const landing = {none:"Connections",radarr:"Discover",silo:"Playing",both:"Home"}[fixture]
  if(kinds.length)expected.push("/api/events")
  if(fixture==="none")expected.push("/api/connections")
  if(fixture==="radarr")expected.push("/api/connections","/api/discover")
  if(fixture==="silo")expected.push("/api/connections","/api/people","/api/plays","/api/streams","/api/viewers")
  if(fixture==="both")expected.push("/api/discover","/api/mismatches","/api/plays","/api/recently-added","/api/servers","/api/stats/watch","/api/streams")
  for (const width of [1440, 390]) {
    await page.setViewportSize({ width, height: 900 })
    const paths = new Set()
    let artwork = false
    const collect = response => {
      const url = new URL(response.url())
      if (url.pathname.startsWith("/api/")) paths.add(url.pathname)
      if (url.hostname === "image.tmdb.org") artwork = true
    }
    page.on("request", collect)
    await page.goto(appURL + "/", { waitUntil: "domcontentloaded" })
    await page.getByRole("heading", { name: landing, exact: true }).waitFor()

    await wait(1500)
    page.off("request", collect)
    console.log(fixture, width, [...paths].sort())
    assert.deepEqual([...paths].sort(), expected.sort())
    assert.equal(artwork,kinds.includes("radarr"))
    if(fixture==="both")assert.equal(await page.locator(".nav a").count(), 12)
    await capture("home-" + width, fixture + " after upgrade opens " + landing)
  }
}
