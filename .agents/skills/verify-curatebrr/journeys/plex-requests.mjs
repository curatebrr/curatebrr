// SPDX-License-Identifier: GPL-2.0-or-later

import { execFileSync } from "node:child_process"
import { fileURLToPath } from "node:url"

const seed = mode => execFileSync("python3", [fileURLToPath(new URL("../scripts/request-watch-seed.py", import.meta.url)), mode])
const titles = [["w7-movie", "Interstellar"], ["w7-series", "Andor"]]

export default async function ({ page, capture, appURL, api, upstream, assert }) {
  seed("seed")
  seed("plex")
  upstream.route("GET /plex-down/identity", 200, { MediaContainer: { machineIdentifier: "plex-requests" } })
  upstream.route("GET /plex-down/library/sections/*", 200, { MediaContainer: { size: 0, Metadata: [] } })
  upstream.route("GET /radarr/api/v3/movie/lookup", 200, [{ id: 6, tmdbId: 157336, title: "Interstellar", year: 2014 }])
  upstream.route("GET /sonarr/api/v3/series/lookup", 200, [{ id: 3, tvdbId: 393189, title: "Andor", year: 2022, seasons: [] }])
  for (const phase of ["confirmed", "offline-silo", "watched"]) {
    if (phase === "offline-silo") seed(phase)
    if (phase === "watched") {
      seed("restore-plex")
      seed("complete")
    }
    const offline = phase === "offline-silo"
    const list = await api("GET", "/api/requests")
    assert.equal(list.status, 200)
    for (const [id, title] of titles) {
      const detail = await api("GET", `/api/requests/${id}`)
      assert.equal(detail.status, 200)
      for (const record of [list.json.find(row => row.id === id), detail.json]) {
        assert.equal(record.progressStatus, offline ? "imported" : "confirmed")
        assert.equal(record.confirmedBy, offline ? undefined : "Plex Video")
        if (offline) assert.match(record.progressProblems.join(" "), /Silo.*(unreadable|offline|unavailable)/i)
        if (id === "w7-series") assert.equal(record.progressCounts.confirmed, offline ? 0 : 1)
        assert.equal(record.watch?.watched, phase === "watched" ? 1 : undefined)
      }
      for (const width of [1440, 390]) {
        await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
        await page.goto(appURL + "/requests")
        const link = page.getByRole("link", { name: `View request: ${title}`, exact: true })
        await link.getByText(offline ? "Imported" : "Confirmed on Plex Video", { exact: true }).waitFor()
        if (id === "w7-movie") await capture(`${phase}-list-${width}`, "Requests show the current acquisition stage")
        await link.click()
        const block = page.locator('section[aria-labelledby="request-heading"]')
        const status = phase === "watched" ? "Watched" : offline ? "Imported" : "Confirmed on Plex Video"
        await block.locator(".request-head").getByText(status, { exact: true }).waitFor()
        if (offline) await block.getByText(/Silo.*(unreadable|offline|unavailable)/i).first().waitFor()
        else await block.getByText("Confirmed on Plex Video", { exact: true }).first().waitFor()
        await block.evaluate(node => node.scrollIntoView({ block: "center", behavior: "instant" }))
        await capture(`${phase}-${id}-${width}`, `${title} shows ${status} and its evidence`, block)
      }
    }
  }
  seed("plex-zero")
  const movie = (await api("GET", "/api/requests/w7-movie")).json
  assert.equal(movie.progressStatus, "imported")
  assert.equal(movie.mediaServers.find(server => server.kind === "plex").status, "unknown")
  const mismatches = (await api("GET", "/api/mismatches")).json.items
  assert(!mismatches.some(row => row.title === "Interstellar"))
  for (const width of [1440, 1280, 768, 390]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
    await page.goto(appURL + "/activity?state=Unknown")
    const row = page.locator(".activityrow").filter({ hasText: "Interstellar" })
    await row.getByText("Unknown", { exact: true }).waitFor()
    await capture(`unknown-${width}`, "A historical zero-byte Plex receipt shows Unknown on Activity")
  }
  assert(upstream.requests().every(request => request.method === "GET"))
}
