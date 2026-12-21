// SPDX-License-Identifier: GPL-2.0-or-later

import { check, editGroups, saveGroups, selectGroups } from "./settings.mjs"

export default async function ({ page, capture, navigate, api, upstream, assert }) {
  await page.setViewportSize({ width: 1440, height: 900 })
  await selectGroups(page, 2)
  await page.getByRole("button", { name: "Continue" }).click()
  const groups = await editGroups(page)
  await check(groups, "Path mapping for Playback").check()
  await saveGroups(page, groups)
  const button = name => page.getByRole("button", { name, exact: true })
  const field = name => page.getByLabel(name, { exact: true })
  const from = field("Path mapping from")
  const to = field("Path mapping to")
  const dialog = page.getByRole("dialog")
  const checkMapping = async (source, target) => {
    assert.equal(await from.inputValue(), source)
    assert.equal(await to.inputValue(), target)
  }
  const bothSizes = async (label, expected, locator) => {
    for (const width of [1440, 390]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
      if (locator) await to.evaluate(input => input.scrollIntoView({ block: "center" }))
      await capture(`${label}-${width}`, expected, locator)
    }
    await page.setViewportSize({ width: 390, height: 844 })
  }
  const save = async (source, target, create = false) => {
    await button("Next: select libraries").click()
    const movies = page.getByRole("checkbox", { name: /Movies/ })
    if (create) await movies.check()
    assert.ok(await movies.isChecked())
    await button("Save connection").click()
    await dialog.waitFor({ state: "hidden" })
    const saved = (await api("GET", "/api/connections")).json.find(row => row.name === "Portable")
    assert.deepEqual(saved.pathMapping, { from: source, to: target })
    await page.reload()
    await button("Edit Portable").click()
    await checkMapping(source, target)
  }
  await button("Add connection").click()
  await checkMapping("", "")
  for (const kind of ["plex", "silo"]) {
    await from.fill("/temporary")
    await to.fill("/discard")
    await field("Kind").selectOption(kind)
    await checkMapping("", "")
  }
  await bothSizes("blank", "New Silo mapping stays blank after switching types", dialog)
  await field("Name").fill("Portable")
  await field("URL").fill(`${upstream.origin}/silo`)
  await field("Silo API key").fill("fixture")
  await button("Load profiles").click()
  await field("Silo profile").selectOption("admin-profile")
  await save("", "", true)
  await from.fill("/imports")
  await to.fill("/library")
  await save("/imports", "/library")
  await bothSizes("mapped", "Saved mapping survives reopening", dialog)
  await from.clear()
  await to.clear()
  await save("", "")
  await bothSizes("cleared", "Cleared mapping stays empty after reload", dialog)
  await button("Cancel").click()
  await navigate("Media servers")
  const card = page.locator(".servercard").filter({ hasText: "Portable" })
  await card.getByText("Portable", { exact: true }).waitFor()
  assert.equal(await card.getByText("Storage anchor").count(), 0)
  assert.equal(await card.getByText("Held refreshes").count(), 0)
  await card.getByText("Healthy", { exact: true }).waitFor()
  assert.equal(await card.getByText("Anchor path").count(), 0)
  await bothSizes("disabled", "Healthy server with no storage check")
  assert.equal(upstream.requests().filter(r => r.path.endsWith("/scan")).length, 0)
}
