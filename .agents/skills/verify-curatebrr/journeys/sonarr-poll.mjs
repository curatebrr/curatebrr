// SPDX-License-Identifier: GPL-2.0-or-later

import { execFileSync } from "node:child_process"
import { readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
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
  const progress = page.locator('section[aria-labelledby="request-heading"]')
  const showRequest = async () => {
    await page.goto(appURL + "/requests")
    await page.getByRole("link", { name: "View request: Andor", exact: true }).click()
    await progress.waitFor()
  }
  await showRequest()
  await page.locator('.live-status[data-live="true"]').first().waitFor({ state: "attached" })
  await capture("open-request", "The requested show has no error before the poll", progress)
  const { scratch } = JSON.parse(readFileSync(".evidence/verify/instance.json", "utf8"))
  const routes = join(scratch, "routes.json")
  const overrides = JSON.parse(readFileSync(routes, "utf8"))
  overrides["GET " + series] = { status: 404, body: {}, delayMs: 1500 }
  writeFileSync(routes, JSON.stringify(overrides))
  for (const [phase, status] of [["removed", 200], ["offline", 503], ["recovered", 200]]) {
    upstream.route("GET " + history, status, [])
    const previous = await request()
    const start = upstream.requests().length
    if (phase === "removed") {
      const response = await fetch(appURL + "/webhooks/arr/" + (await sonarr()).id, {
        method: "POST",
        headers: { Authorization: "Basic " + Buffer.from("fixture-webhook-user:fixture-webhook-password").toString("base64") },
        body: JSON.stringify({ eventType: "Download" }),
      })
      assert.equal(response.status, 204)
    } else {
      upstream.route("GET " + series, 404, {})
      await restart()
    }
    const failed = status === 503
    const reads = () => upstream.requests().slice(start).filter(r => r.path.startsWith("/sonarr/"))
    await until(async () => {
      if (failed) return (await sonarr()).health.lastError?.includes("503")
      return (await request()).updatedAt !== previous.updatedAt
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

    if (phase !== "removed") await showRequest()
    await progress.getByText(saved.problem, { exact: true }).waitFor()
    await capture(phase + "-request", "Andor shows the series 404", progress)
    await page.goto(appURL + "/connections")
    await row.getByText(failed ? "Poll failed" : "Poll healthy", { exact: true }).waitFor()
    await capture(phase + "-connection", "Sonarr history returned " + status, row)
  }
}
