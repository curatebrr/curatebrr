// SPDX-License-Identifier: GPL-2.0-or-later

import { readFileSync, writeFileSync } from "node:fs"
import path from "node:path"

export default async function({ page, navigate, capture, api, assert, until }) {
  const run = JSON.parse(readFileSync(path.resolve(".evidence/verify/instance.json"), "utf8"))
  const configFile = path.join(run.scratch, "tautulli.json")
  const config = value => writeFileSync(configFile, JSON.stringify({ count: 2500, straddle: true, malformed: true, ...value }))
  await navigate("Connections")
  const section = page.getByRole("region", { name: "Tautulli history import" })
  await section.getByText("Ready to import", { exact: true }).waitFor()
  for (const width of [390, 1440]) { await page.setViewportSize({ width, height: 1000 }); await capture(`idle-${width}`, "Saved Tautulli connection has an available Import history action", section) }
  config({ error: true })
  await section.getByRole("button", { name: "Import history", exact: true }).click()
  await section.getByRole("alert").waitFor()
  for (const width of [390, 1440]) { await page.setViewportSize({ width, height: 1000 }); await capture(`error-${width}`, "A sanitized error explains that the connection needs correction and offers Resume import", section) }
  config({})
  await section.getByRole("button", { name: "Resume import", exact: true }).click()
  await section.getByText("Importing", { exact: true }).waitFor()
  for (const width of [390, 1440]) { await page.setViewportSize({ width, height: 1000 }); await capture(`running-${width}`, "Import runs in background and reports committed progress", section) }
  await section.getByText("Import complete", { exact: true }).waitFor({ timeout: 60000 })
  for (const width of [390, 1440]) { await page.setViewportSize({ width, height: 1000 }); await capture(`done-${width}`, "Completed import shows counts, cutoff, watched flags and potential Silo overlap", section) }
  const source = (await api("GET", "/api/connections")).json.find(c => c.kind === "tautulli")
  const progress = (await api("GET", `/api/watch/tautulli/${source.id}`)).json
  assert.equal(progress.imported, 2398)
  assert.equal(progress.rowsRead, 2500)
  assert.equal(progress.skippedCutoff, 100)
  assert.equal(progress.skippedOverlap, 1)
  assert.equal(progress.skippedMalformed, 1)
  assert.equal(progress.siloOverlap, 2)
  config({ malformed: false })
  await section.getByRole("button", { name: "Run again", exact: true }).click()
  await section.getByText("Importing", { exact: true }).waitFor()
  for (const width of [390, 1440]) { await page.setViewportSize({ width, height: 1000 }); await capture(`rerunning-${width}`, "Run again starts a reconciliation import", section) }
  await section.getByText("Import complete", { exact: true }).waitFor({ timeout: 60000 })
  for (const width of [390, 1440]) { await page.setViewportSize({ width, height: 1000 }); await capture(`rerun-done-${width}`, "A corrected source row is recovered and existing plays stay unique", section) }
  const repeated = (await api("GET", `/api/watch/tautulli/${source.id}`)).json
  assert.equal(repeated.imported, 1)
  assert.equal(repeated.existing, 2398)
  assert(!JSON.stringify(progress).includes("fixture-tautulli-secret"))
}
