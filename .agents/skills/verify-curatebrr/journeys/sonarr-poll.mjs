// SPDX-License-Identifier: GPL-2.0-or-later

import { execFileSync } from "node:child_process"
import { fileURLToPath } from "node:url"

export default async function ({ page, appURL, api, upstream, restart, capture, until, assert }) {
  execFileSync("python3", [fileURLToPath(new URL("../scripts/request-watch-seed.py", import.meta.url)), "seed"])
  const history = "/sonarr/api/v3/history/since"
  const series = "/sonarr/api/v3/series/3"
  const read = async path => {
    const { status, json } = await api("GET", path)
    assert.equal(status, 200)
    return json
  }
  const sonarr = async () => (await read("/api/connections")).find(c => c.kind === "sonarr")
  const request = () => read("/api/requests/w7-series")
  const health = await read("/health")
  assert.deepEqual(health, { status: "ok", version: health.version })
  assert.ok(health.version)
  assert.equal((await request()).problem, "")
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto(appURL + "/connections")
  const row = page.locator(".connectionrow").filter({ hasText: "Sonarr" })
  await row.getByText("Poll healthy", { exact: true }).waitFor()
  await capture("before", "Sonarr is healthy before removal", row)

  upstream.route("GET /sonarr/api/v3/series/lookup", 200, [{ tvdbId: 393189, title: "Andor", year: 2022, seasons: [] }])
  upstream.route("GET /sonarr/api/v3/series", 200, [])
  upstream.route("GET " + series, 404, {})
  for (const [phase, status] of [["removed", 200], ["offline", 503], ["recovered", 200]]) {
    upstream.route("GET " + history, status, [])
    const start = upstream.requests().length
    await restart()
    const failed = status === 503
    const reads = () => upstream.requests().slice(start).filter(r => r.path.startsWith("/sonarr/"))
    await until(async () => {
      if (failed) return (await sonarr()).health.lastError?.includes("503")
      return reads().some(r => r.path === series) && (await request()).problem.includes("404")
    }, phase)
    const expected = [["GET", history, status]]
    if (!failed) expected.push(["GET", series, 404])
    assert.deepEqual(reads().map(r => [r.method, r.path, r.status]), expected)
    assert.deepEqual(await read("/health"), health)
    const connection = await sonarr()
    const saved = await request()
    assert.match(saved.problem, /Sonarr returned HTTP 404/)
    assert.equal(connection.health.unhealthy, failed, phase)
    if (failed) assert.match(connection.health.lastError, /503/)
    else assert.ok(!connection.health.lastError)

    await page.goto(appURL + "/connections")
    await row.getByText(failed ? "Poll failed" : "Poll healthy", { exact: true }).waitFor()
    await capture(phase + "-connection", "Sonarr history returned " + status, row)
    await page.goto(appURL + "/requests")
    await page.getByRole("link", { name: "View request: Andor", exact: true }).click()
    const progress = page.locator('section[aria-labelledby="request-heading"]')
    await progress.getByText(saved.problem, { exact: true }).waitFor()
    await capture(phase + "-request", "Andor still shows the series 404", progress)
  }
}
