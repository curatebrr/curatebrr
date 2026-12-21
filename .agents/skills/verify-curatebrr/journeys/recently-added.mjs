// SPDX-License-Identifier: GPL-2.0-or-later

import { execFileSync } from "node:child_process"
import { readFileSync, writeFileSync } from "node:fs"
import path from "node:path"

export default async function ({ page, origin, capture, upstream, assert, until }) {
  const run = JSON.parse(readFileSync(".evidence/verify/instance.json", "utf8"))
  const script = data => writeFileSync(path.join(run.scratch, "additions.json"), JSON.stringify(data))
  const ago = minutes => Date.now() - minutes * 60_000
  const additions = {
    silo: {
      movies: [
        { type: "movie", content_id: "movie-tmdb-329865", title: "Arrival", added_at: new Date(ago(3)).toISOString() },
        { type: "movie", content_id: "movie-tmdb-693134", title: "Dune: Part Two" },
      ],
      tv: [
        { type: "episode", content_id: "episode-tvdb-371980-2-7", series_title: "Severance", title: "Chikhai Bardo", added_at: new Date(ago(90)).toISOString() },
        { type: "episode", content_id: "episode-tvdb-403245-3-1", series_title: "The Bear", title: "Tomorrow", added_at: new Date(ago(1441)).toISOString() },
      ],
    },
    plex: {
      movies: [{ type: "movie", ratingKey: "1", Guid: [{ id: "tmdb://329865" }], title: "Arrival", addedAt: Math.floor(ago(61) / 1000) }],
      tv: [{ type: "episode", ratingKey: "3", grandparentGuid: "plex://show/severance", grandparentRatingKey: "10", parentIndex: 2, index: 7 }],
      music: [{ type: "album", ratingKey: "2", parentTitle: "Radiohead", title: "In Rainbows", addedAt: Math.floor(ago(250) / 1000) }],
    },
  }
  const row = page.getByRole("region", { name: "Recently added", exact: true })
  const chip = name => row.getByRole("button", { name, exact: true })
  const link = name => row.getByRole("link", { name: new RegExp(`^${name},`) })
  const cards = row.getByRole("heading", { level: 3 })
  const both = async (label, expected) => {
    for (const width of [390, 1440]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
      await capture(`${label}-${width}`, expected)
    }
    await page.setViewportSize({ width: 390, height: 844 })
  }
  await row.getByText("No recent additions.").waitFor()
  await page.getByText("Nothing is playing on Plex or Silo.").waitFor({ timeout: 60_000 })
  await both("empty", "An empty Recently added row between Now playing and Plays")
  script({ ...additions, delayMs: 1500 })
  const before = upstream.requests().length
  await page.reload()
  await row.locator(".skeleton").first().waitFor()
  await capture("loading-390", "Poster skeletons during the catalog read", row)
  await link("Arrival").waitFor()
  const reads = upstream.requests().slice(before).filter(r => r.path.endsWith("/all") || r.path.endsWith("/catalog"))
  assert.equal(reads.length, 4)
  for (const read of reads) {
    const query = new URLSearchParams(read.query)
    assert.equal(query.get(read.path.endsWith("/catalog") ? "limit" : "X-Plex-Container-Size"), "20")
    if (read.path.endsWith("/all")) {
      assert.equal(query.get("sort"), "addedAt:desc")
      assert.equal(query.get("X-Plex-Container-Start"), "0")
    }
    assert.equal(read.status, 200)
  }
  assert.deepEqual(await cards.allTextContents(), ["Arrival", "Severance", "In Rainbows", "The Bear", "Dune: Part Two"])
  for (const name of ["Plex", "Silo"]) await link("Arrival").getByRole("img", { name, exact: true }).waitFor()
  await row.getByText("S2 · E7 · Chikhai Bardo").waitFor()
  await row.getByText("Radiohead").waitFor()
  await row.getByText("Added Unknown").waitFor()
  await both("all", "One Arrival with both server marks, two episodes, Radiohead's album and a movie with unknown date")
  execFileSync(process.execPath, [path.resolve(".agents/skills/verify-curatebrr/scripts/verify.mjs"), "fixture", "recent-tv"])
  script(additions)
  await chip("TV").focus()
  await page.keyboard.press("Enter")
  await link("Arrival").waitFor({ state: "hidden" })
  await link("Severance").waitFor()
  assert.equal(await chip("TV").getAttribute("aria-pressed"), "true")
  assert.deepEqual(await cards.allTextContents(), ["Severance", "The Bear"])
  for (const name of ["Plex", "Silo"]) await link("Severance").getByRole("img", { name, exact: true }).waitFor()
  await both("tv", "TV selected with one Severance episode marked on both servers")
  await page.route("**/api/recently-added", route => route.fulfill({ status: 500, json: { error: "Recently added unavailable" } }))
  await chip("All").click()
  await row.getByText("Recently added could not be read.", { exact: false }).first().waitFor({ timeout: 20_000 })
  await link("Arrival").waitFor()
  await both("cached", "A failed refetch leaves the cards visible with Retry")
  await page.unroute("**/api/recently-added")
  await chip("Retry").click()
  await row.getByRole("alert").waitFor({ state: "hidden" })
  assert.equal(upstream.requests().filter(r => r.path === "/plex-video/library/metadata/10").length, 1)
  for (const [filter, title, destination] of [
    ["TV", "Severance", "/tv/371980"],
    ["Music", "In Rainbows", "/artist/a74b1b7f-71a5-4011-9441-d0b5e4122711"],
    ["Movies", "Arrival", "/movie/329865"],
  ]) {
    await chip(filter).click()
    await until(async () => (await chip(filter).getAttribute("aria-pressed")) === "true", `Select ${filter}`)
    await link(title).waitFor()
    assert.deepEqual(await cards.allTextContents(), {
      TV: ["Severance", "The Bear"],
      Music: ["In Rainbows"],
      Movies: ["Arrival", "Dune: Part Two"],
    }[filter])
    await link(title).press("Enter")
    await page.waitForURL(url => url.pathname === destination)
    await page.getByRole("button", { name: "Back", exact: true }).waitFor()
    await page.getByRole("heading", { level: 1 }).first().waitFor()
    await page.goBack()
    await link(title).waitFor()
    await until(() => link(title).evaluate(el => el === document.activeElement), "Back focuses the same addition")
    assert.equal(await chip(filter).getAttribute("aria-pressed"), "true", "Back keeps the chosen media type")
    await page.goto(origin)
    await link("Arrival").waitFor()
  }
  script({ down: true })
  await page.reload()
  await row.getByRole("alert").waitFor()
  assert.equal(await cards.count(), 0)
  assert.match(await row.getByRole("alert").innerText(), /^No additions/)
  await both("failed", "A failed read offers Retry without hiding Plays")
  script(additions)
  await chip("Retry").click()
  await link("Arrival").waitFor()
  assert.equal(await row.getByRole("alert").count(), 0)
  assert.deepEqual(upstream.requests().filter(r => r.method !== "GET"), [])
}
