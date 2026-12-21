// SPDX-License-Identifier: GPL-2.0-or-later

export default async function ({ page, navigate, capture, api, upstream, assert }) {
  const region = name => page.getByRole("region", { name, exact: true })
  const boards = region("Leaderboards")
  const type = page.getByLabel("Media type", { exact: true })
  const user = page.getByLabel("User or person", { exact: true })
  const select = async action => {
    const response = page.waitForResponse(r => new URL(r.url()).pathname === "/api/stats/watch")
    await action()
    assert.equal((await response).status(), 200)
    await page.locator(".stats-body:not(.stale)").waitFor()
  }
  const before = upstream.requests().length
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
    await page.goto(new URL("/discover", page.url()).href)
    await page.getByRole("heading", { name: "Discover", exact: true }).waitFor()
    await navigate("Play stats")
    await boards.waitFor()
    const shot = async (label, expected) => {
      await page.evaluate(() => window.scrollTo(0, 0))
      const viewport = page.viewportSize()
      const height = await page.evaluate(() => {
        const pane=document.querySelector(".reading-pane")
        return document.documentElement.scrollHeight + pane.scrollHeight - pane.clientHeight
      })
      await page.setViewportSize({ width, height })
      await capture(`${label}-${width}`, expected)
      await page.setViewportSize(viewport)
    }
    const names = () => boards.getByRole("heading", { level: 3 }).allTextContents()
    assert.deepEqual(await names(), ["Most played movies", "Most played shows", "Most played artists", "Most active libraries"])
    await boards.getByRole("button", { name: "Most popular" }).click()
    assert.deepEqual(await names(), ["Most popular movies", "Most popular shows", "Most popular artists", "Most active libraries"])
    await boards.getByRole("button", { name: "Compare" }).click()
    assert.deepEqual(await names(), [
      "Most played movies", "Most played shows", "Most played artists",
      "Most popular movies", "Most popular shows", "Most popular artists", "Most active libraries",
    ])
    const columns = await boards.locator(".card").evaluateAll(cards => new Set(cards.map(card => card.getBoundingClientRect().left)).size)
    assert.equal(columns, width === 390 ? 1 : 3)
    const all = (await api("GET", "/api/stats/watch")).json
    assert.equal(all.leaderboards.played.track[0].name, "Radiohead")
    assert.equal(await region("Most played movies").getByRole("link", { name: "Arrival" }).getAttribute("href"), "/movie/329865")
    assert.equal(await region("Most popular shows").getByRole("link", { name: "Severance" }).getAttribute("href"), "/tv/371980")
    assert.equal(await region("Most popular artists").getByRole("link", { name: "Radiohead" }).getAttribute("href"), "/artist/a74b1b7f-71a5-4011-9441-d0b5e4122711")
    await shot("all", "Compare shows all seven boards after the chart and four totals.")
    await select(() => type.selectOption("track"))
    assert.deepEqual(await names(), ["Most played artists", "Most popular artists", "Most active libraries"])
    await shot("music", "Music leaves only artists and their library.")
    await select(() => type.selectOption(""))
    await select(() => user.selectOption({ label: "Mara (Silo)" }))
    assert.deepEqual(await names(), ["Most played movies", "Most popular movies", "Most active libraries"])
    assert.equal(await region("Most popular movies").getByRole("listitem").first().locator("span").last().textContent(), "1")
    await shot("user", "Mara on Silo has movies only and counts once.")
    await select(() => user.selectOption({ index: 0 }))
    await select(() => page.getByRole("group", { name: "Show", exact: true }).getByRole("button", { name: "Duration" }).click())
    assert.equal(await boards.getByText("People", { exact: true }).count(), 3)
    assert.equal(await boards.getByText("Duration", { exact: true }).count(), 4)
    await shot("duration", "Duration changes played titles and libraries. Popularity still counts people.")
    await select(() => page.getByRole("button", { name: "7 days", exact: true }).click())
    await select(() => type.selectOption("other"))
    await page.getByRole("heading", { name: "No plays in the last 7 days" }).waitFor()
    assert.equal(await boards.count(), 0)
    await shot("empty", "The empty week shows Clear filters and no boards.")
  }
  assert.deepEqual(upstream.requests().slice(before).filter(request => request.method !== "GET" || request.unexpected), [])
}
