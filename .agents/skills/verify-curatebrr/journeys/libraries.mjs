// SPDX-License-Identifier: GPL-2.0-or-later

import { execFileSync } from "node:child_process"
import { readFileSync, writeFileSync } from "node:fs"
import path from "node:path"

export default async function ({ page, capture, navigate, upstream, assert }) {
  const run = JSON.parse(readFileSync(".evidence/verify/instance.json", "utf8"))
  const plex = data => writeFileSync(path.join(run.scratch, "counts.json"), JSON.stringify(data))
  const reads = () => upstream.requests().filter(request => {
    const q = new URLSearchParams(request.query)
    return q.get("X-Plex-Container-Size") === "0" || q.get("skip_total") === "false"
  })
  const card = name => page.getByRole("region", { name: `${name} · Libraries`, exact: true })
  const both = async (label, expected) => {
    for (const width of [390, 1440]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
      await page.evaluate(() => window.scrollTo(0, 0))
      await capture(`${label}-${width}`, expected)
    }
    await page.setViewportSize({ width: 390, height: 844 })
  }
  const silo = card("Silo")
  const music = card("Plex")
  const television = silo.getByText("172 · Unknown · 4,961")
  const tracks = music.getByText("136 · 1,225 · 17,599")
  plex({ down: true })
  await navigate("Media servers")
  await television.waitFor()
  await silo.getByText("594 movies").waitFor()
  const retry = music.getByRole("button", { name: "Retry" })
  await retry.waitFor()
  await both("failed", "Plex offers Retry while Silo shows its movie and TV totals with an unknown season count")
  assert.equal(reads().filter(r => r.status === 503).length, 6)
  assert.equal(reads().filter(r => r.status === 200).length, 3)
  plex({ delayMs: 2000 })
  await retry.focus()
  await page.keyboard.press("Enter")
  await music.getByRole("status").waitFor()
  await capture("retry", "Only Plex is counting again", music)
  await tracks.waitFor()
  await music.getByText("19 · 32 · 467").waitFor()
  await television.waitFor()
  assert.equal(await music.getByRole("row").count(), 3)
  assert.equal(await page.getByText(/^Counted /).count(), 2)
  assert.equal(reads().length, 15)
  assert.ok(reads().every(r => r.method === "GET" && r.hasCredential && !r.unexpected))
  await both("counted", "Both cards show only selected libraries, counted times and legends")
  await page.reload()
  await tracks.waitFor()
  await television.waitFor()
  assert.equal(reads().length, 15, "Reload uses both cached results")
  execFileSync(process.execPath, [".agents/skills/verify-curatebrr/scripts/verify.mjs", "fixture", "libraries", "empty"])
  await page.reload()
  await music.getByText("No libraries selected.").waitFor()
  await television.waitFor()
  assert.equal(reads().length, 15)
  await capture("empty", "Plex selection cleared without a catalog read", music)
  assert.ok(upstream.requests().every(r => !r.path.endsWith("/scan") && !r.path.endsWith("/refresh")))
}
