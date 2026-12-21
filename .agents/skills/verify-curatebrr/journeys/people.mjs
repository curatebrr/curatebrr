// SPDX-License-Identifier: GPL-2.0-or-later

// Run `fixture watching`, then `fixture people`.
export default async function ({ page, navigate, capture, api, upstream, assert, until }) {
  // Sign-in lands on Home, whose catalog reads can outlast the heading.
  await page.locator('[aria-labelledby="home-added"][aria-busy="false"]').waitFor()
  const before = upstream.requests().length
  // The recorder may store new Plex plays meanwhile, so compare the plays the drive began with.
  let kept
  const plays = async () => {
    const items = (await api("GET", "/api/plays?limit=500&short=show")).json.items
    kept ??= new Set(items.map(item => item.id))
    return items.filter(item => kept.has(item.id))
  }
  const stats = async search => (await api("GET", `/api/stats/watch?period=30d${search}`)).json
  const tile = async (label = "Users") =>
    (await page.locator(".stats-body:not(.stale) .stat").filter({ has: page.locator(".label", { hasText: new RegExp(`^${label}$`) }) }).locator(".value").textContent({ timeout: 2000 }).catch(() => "")).trim()
  const topViewers = async () =>
    (await page.locator("section[aria-labelledby=stats-viewers] tbody tr td:first-child").allTextContents()).map(text => text.trim().slice(1))
  const openStats = async width => {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
    await page.goto(new URL("/stats", page.url()).href)
    await page.getByText("Most streams at once", { exact: true }).waitFor()
    await page.locator(".stats-body:not(.stale)").waitFor()
  }
  const filter = page.getByLabel("User or person", { exact: true }).filter({ visible: true })
  const filterOptions = async () => {
    await until(() => filter.isEnabled(), "the user or person filter is ready")
    return (await filter.locator("option").allTextContents()).map(text => text.trim())
  }

  // Hold one real list until the other arrives. Reverse the order on desktop.
  const openWithDelay = async (path, width) => {
    const [late, first] = width === 390 ? ["people", "viewers"] : ["viewers", "people"]
    const pattern = `**/api/${late}`
    let held
    await page.route(pattern, route => { held = route }, { times: 1 })
    const response = page.waitForResponse(`**/api/${first}`)
    if (path === "stats") await openStats(width)
    else {
      await page.goto(new URL("/watching", page.url()).href)
      await page.getByRole("region", { name: /^History/ }).waitFor()
      if (width === 390) await page.getByRole("button", { name: "Filters", exact: true }).click()
    }
    await until(() => held, `waiting for ${late} on ${path}`)
    try {
      const loaded = await response
      assert.equal(loaded.status(), 200)
      await loaded.finished()
      await filter.waitFor()
      await page.evaluate(() => new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done))))
      assert(await filter.isDisabled(), `${path} offered choices before ${late} arrived`)
      assert.deepEqual(await filter.locator("option").allTextContents(), ["Loading users…"])
      await capture(`${path}-pending-${width}`, `${first} loaded while ${late} is pending at ${width}px`)
    } finally {
      await held.continue()
    }
    return filterOptions()
  }

  const original = await plays()
  assert(original.length > 40, "the fixture holds the month of plays")
  const viewers = (await api("GET", "/api/viewers")).json.items
  const plexSoren = viewers.find(v => v.serverKind === "plex" && v.name === "Soren")
  const siloSoren = viewers.find(v => v.serverKind === "silo" && v.name === "Soren")
  const office = viewers.find(v => v.name === " SOREN ")
  assert(plexSoren && siloSoren && office, "the fixture has Soren on Plex, Silo and a second Silo profile")

  const suggestions = (await api("GET", "/api/people/suggestions")).json.items
  console.log("suggestions", JSON.stringify(suggestions.map(s => [s.name, s.viewers.map(v => `${v.name}/${v.serverKind}`)])))
  const soren = suggestions.find(s => s.viewers.some(v => v.id === plexSoren.id))
  assert(soren, "Soren is suggested")
  assert.equal(soren.name, "Soren", "a suggestion takes the name most of its viewers carry")
  assert.deepEqual(soren.viewers.map(v => v.id).sort(), [plexSoren.id, siloSoren.id, office.id].sort(), "case and spaces are ignored")
  assert.deepEqual((await api("GET", "/api/people")).json.items, [], "a suggestion joins nothing")

  const separate = await stats("")
  await openStats(390)
  assert.equal(await tile(), String(separate.viewers))
  await capture("stats-separate-390", `Before joining: ${separate.viewers} viewers, Soren on Plex and Silo listed apart`)

  const joined = await api("POST", "/api/people", { name: "Soren", viewers: [plexSoren.id, siloSoren.id] })
  assert.equal(joined.status, 201, joined.text)
  const person = joined.json
  assert.deepEqual(await plays(), original, "joining changed a play")
  const together = await stats("")
  assert.equal(together.viewers, separate.viewers - 1, "Plex and Silo Soren count once")
  assert(together.topViewers.some(v => v.key === `person:${person.id}` && v.name === "Soren" && v.serverKind === null))
  assert(!together.topViewers.some(v => v.key === `viewer:${plexSoren.id}` || v.key === `viewer:${siloSoren.id}`), "a joined viewer still counts alone")

  for (const width of [390, 1440]) {
    const options = await openWithDelay("stats", width)
    assert.equal(await tile(), String(together.viewers), "the Viewers tile counts the person once")
    const names = await topViewers()
    assert.equal(names.filter(name => name === "Soren").length, 1, `Soren once in Top users: ${names}`)
    console.log("filter options", width, JSON.stringify(options))
    assert.equal(options.filter(name => name === "Soren").length, 1, "Soren is one choice")
    assert(!options.includes("Soren (Plex)") && !options.includes("Soren (Silo)"), "a joined viewer is listed apart")
    assert(options.includes("SOREN (Silo)"), "the unjoined office profile names its media server beside the person Soren")
    await capture(`stats-joined-${width}`, `Joined: ${together.viewers} viewers, Soren once in the tile, Top users and the filter at ${width}px`)

    await page.goto(new URL("/stats?split=viewer", page.url()).href)
    await page.locator(".stats-body:not(.stale)").waitFor()
    await until(() => filter.isEnabled(), "the viewer split has user names")
    const legend = (await page.getByRole("list", { name: "Series", exact: true }).locator("li").allTextContents()).map(text => text.replace(/\s+[\d.,]+( plays?)?$/, "").trim())
    console.log("viewer split", width, JSON.stringify(legend))
    assert.equal(legend.filter(name => name === "Soren").length, 1, "Soren is one series")
    await capture(`stats-split-${width}`, `Split by viewer stacks Soren once at ${width}px`)

    await filter.selectOption(`person:${person.id}`)
    await until(async () => new URL(page.url()).searchParams.get("person") === String(person.id), "person in the address")
    await until(
      async () => (await page.locator(".stats-why li").allTextContents()).some(text => text.trim() === "User split is off. Person is set to Soren."),
      "the viewer split turns off under the person filter with its reason"
    )
    const filtered = await stats(`&person=${person.id}`)
    const [plex, silo] = [await stats(`&viewer=${plexSoren.id}`), await stats(`&viewer=${siloSoren.id}`)]
    assert.equal(filtered.plays, plex.plays + silo.plays, "the person filter reads both viewers")
    assert.equal(filtered.viewers, 1)
    await until(
      async () => (await tile("Plays")) === filtered.plays.toLocaleString("en-US") && (await tile()) === String(filtered.viewers),
      "the Plays and Users tiles show the person's counts"
    )
    await capture(`stats-person-${width}`, `Filtered to the person Soren: ${filtered.plays} plays from Plex and Silo at ${width}px`)

    const historyOptions = await openWithDelay("watching", width)
    const history = page.getByRole("region", { name: /^History/ })
    assert.deepEqual(historyOptions, options, "History and Play stats offer the same people and separate viewers")
    assert.equal(historyOptions.filter(name => name === "Soren").length, 1, `History lists Soren once: ${historyOptions}`)
    await filter.selectOption(`person:${person.id}`)
    await until(async () => new URL(page.url()).searchParams.get("person") === String(person.id), "person in the History address")
    const byPerson = (await api("GET", `/api/plays?person=${person.id}&limit=500&short=show`)).json
    const kinds = new Set(byPerson.items.map(item => item.serverKind))
    assert(kinds.has("plex") && kinds.has("silo"), "History by person holds Plex and Silo plays")
    assert(byPerson.items.every(item => item.viewerId === plexSoren.id || item.viewerId === siloSoren.id), "a play by someone else")
    await until(async () => (await history.locator(".history-list").count()) > 0, "History lists plays")
    await capture(`history-person-${width}`, `History filtered to the person Soren at ${width}px`)
  }

  const separated = await api("DELETE", `/api/people/${person.id}`)
  assert.equal(separated.status, 204)
  assert.deepEqual(await plays(), original, "separating changed a play")
  const after = await stats("")
  assert.equal(after.viewers, separate.viewers, "separating restores both viewers")
  await openStats(390)
  assert.equal(await tile(), String(separate.viewers))
  assert.deepEqual((await api("GET", "/api/people")).json.items, [])
  await capture("stats-separated-390", `Separated: ${after.viewers} viewers again`)

  const sent = upstream.requests().slice(before)
  const background = /\/(admin\/sessions|status\/sessions|identity|library\/sections|system\/info)$/
  const media = sent.filter(request => /^\/(silo|plex)/.test(request.path) && (request.method !== "GET" || !(background.test(request.path) ||
      (request.path === "/plex-watch/library/sections/music/all" && new URLSearchParams(request.query).get("title") === "Radiohead"))))
  assert.deepEqual(media, [], "people sent a request to a media server")
  assert.deepEqual(sent.filter(request => request.unexpected), [])
}
