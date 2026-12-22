import assert from "node:assert/strict"

export async function completeRequestJourneys({ page, navigate, capture, configure }) {
  for (const variant of [
    { status: "In library", tracks: 2 },
    { status: "Partially in library", tracks: 1 },
    { status: "Not in library", tracks: 0 },
    { status: "Unknown", tracks: 0 },
  ]) {
    configure(variant.status)
    for (const width of [390, 1440]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
      await navigate("Search")
      await page.reload({ waitUntil: "domcontentloaded" })
      await page.getByLabel("Search titles", { exact: true }).fill("Known artist")
      await page.getByRole("button", { name: "Search", exact: true }).click()
      await page.getByRole("link", { name: "View artist: Known artist", exact: true }).click()
      await page.waitForURL(url => url.pathname.startsWith("/artist/"))
      const detail = page.locator("article.title-page")
      await detail.getByText(variant.status, { exact: true }).waitFor()
      if (variant.status === "Unknown") await detail.getByRole("alert").first().waitFor()
      else {
        await detail.getByText(`${variant.tracks} observed tracks`, { exact: false }).first().waitFor()
        assert.equal(
          await detail.getByRole("link", { name: "Open Plex Music", exact: true }).count(),
          variant.tracks ? 1 : 0
        )
      }
      assert.ok(await detail.getByRole("link", { name: "Open Lidarr", exact: true }).count())
      for (const href of await detail.getByRole("link").evaluateAll(links => links.map(link => link.href))) {
        const url = new URL(href)
        assert.equal(url.username, "")
        assert.equal(url.password, "")
        assert.equal(url.searchParams.has("X-Plex-Token"), false)
      }
      await capture(
        `t6-artist-${variant.status.toLowerCase().replaceAll(" ", "-")}-${width}`,
        `Artist page ${variant.status}, Plex catalog counts and native links`,
        detail
      )
    }
  }
  await navigate("Search")
  await page.locator("article.title-page").waitFor({ state: "detached" })
  configure("off")
  await page.setViewportSize({ width: 390, height: 844 })
}
