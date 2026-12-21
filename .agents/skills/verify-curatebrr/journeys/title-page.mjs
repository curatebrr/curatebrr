// Search to a managed movie's title page: In Radarr badge, live Open links in Current status,
// TMDB details unavailable without a key, and no request is created by viewing.
// Precondition: `verify.mjs fixture managed-title` before driving.
export default async function ({ page, capture, navigate, api, upstream, assert }) {
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
    await navigate("Search")
    await page.getByLabel("Search titles", { exact: true }).fill("Existing movie")
    await page.getByRole("button", { name: "Search", exact: true }).click()
    await page.getByRole("link", { name: "View movie: Existing movie", exact: true }).click()
    await page.waitForURL(url => url.pathname === "/movie/70001")
    const detail = page.getByRole("article", { name: "Existing movie", exact: true })
    await detail.getByText("In Radarr", { exact: true }).waitFor()
    assert.equal(await page.title(), "Existing movie · curatebrr")
    for (const name of ["Open Silo", "Open Plex Video", "Open Radarr"])
      await detail.getByRole("link", { name, exact: true }).waitFor()
    await detail.getByRole("heading", { name: "Current status", level: 2, exact: true }).waitFor()
    assert.equal(await detail.getByText("In library", { exact: true }).count(), 2, "Silo and Plex match by identity despite different arr paths")
    for (const href of await detail.getByRole("link").evaluateAll(links => links.map(link => link.href)))
      assert.equal(new URL(href).searchParams.has("X-Plex-Token"), false, "No Plex token in links")
    await capture(`title-existing-movie-${width}`, `Managed movie page at ${width}px with live Silo, Plex and Radarr links`)
  }
  const { json: records } = await api("GET", "/api/requests")
  assert.equal(records.some(record => record.tmdbId === 70001), false, "Viewing a title creates no request")
  const writes = upstream.requests().filter(request => request.method !== "GET")
  assert.deepEqual(writes, [], "Viewing a title sends no write to any arr or media server")
}
