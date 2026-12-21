// SPDX-License-Identifier: GPL-2.0-or-later

import { check, editGroups, saveGroups, selectGroups } from "./settings.mjs"

// Start with --tmdb and run fixture watching before this journey.
export default async function ({ assert, page, context, appURL, api, upstream, capture, restart }) {
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto(appURL + "/connections")
  const settings = async () => (await api("GET", "/api/groups")).json
  const initial = await settings()
  const id = kind => Object.keys(initial.kinds).find(key => initial.kinds[key] === kind)
  const edit = async (name, label, enabled) => {
    await page.getByRole("button", { name: "Edit " + name, exact: true }).click()
    const dialog = page.getByRole("dialog")
    await check(dialog, label).setChecked(enabled)
    await capture("edit-" + label.toLowerCase() + "-" + enabled, name + " independent uses")
    await dialog.getByRole("button", { name: "Save connection" }).click()
    await dialog.waitFor({ state: "hidden" })
  }
  await edit("Radarr", "Refreshes", false)
  const split = (await settings()).settings.connections[id("radarr")]
  assert.equal(split.requests, true)
  assert.equal(split.refreshes, false)
  await edit("Radarr", "Pause", true)
  const paused = await settings()
  assert.equal(paused.resolved.groups.requests.connections[id("radarr")], undefined)
  assert.deepEqual(paused.settings.connections[id("radarr")], { ...split, paused: true })
  await restart()
  await page.reload()
  assert.deepEqual(await settings(), paused)
  await edit("Radarr", "Pause", false)
  assert.deepEqual((await settings()).settings.connections[id("radarr")], split)

  let dialog = await editGroups(page)
  await selectGroups(dialog, 2)
  await check(dialog, "TMDB API").uncheck()
  await saveGroups(page, dialog)
  dialog = await editGroups(page)
  await check(dialog, "Requests").check()
  await check(dialog, "TMDB API").check()
  assert.equal(await check(dialog, "TMDB API").getAttribute("aria-describedby"), null)
  assert.equal(await dialog.getByText(/Choose Requests on a Radarr/).count(), 0)
  await check(dialog, "Requests").uncheck()
  await saveGroups(page, dialog)

  const monitor = await context.newPage()
  const paths = []
  monitor.on("request", request => paths.push(new URL(request.url()).pathname))
  const start = upstream.requests().length
  await monitor.goto(appURL + "/watching?type=track")
  const track = monitor.locator(".history-row").filter({ hasText: "Reckoner" }).first()
  await track.waitFor()
  assert.match(await track.innerText(), /Radiohead/)
  assert.equal(await monitor.locator(".nav a[href='/requests']").count(), 0)
  for (const width of [1440, 1280, 768, 390]) {
    await monitor.setViewportSize({ width, height: 900 })
    await capture("music-" + width, "Playback retains music history without Requests", monitor.locator("body"))
  }
  assert.ok(!upstream.requests().slice(start).some(r => r.path.startsWith("/lidarr/")))
  assert.ok(!paths.some(path => path.startsWith("/api/requests")))
  dialog = await editGroups(page)
  await check(dialog, "Recording").uncheck()
  await saveGroups(page, dialog)
  await monitor.getByRole("region", { name: /^History/ }).waitFor({ state: "detached" })
  await monitor.locator(".nav a[href='/stats']").waitFor({ state: "detached" })
  paths.length = 0
  await monitor.goto(appURL + "/")
  await monitor.getByRole("heading", { name: "Playing", exact: true }).waitFor()
  await monitor.getByText("Current streams.", { exact: true }).waitFor()
  assert.ok(paths.includes("/api/streams"))
  assert.ok(!paths.some(path => /^\/api\/(plays|viewers|people|stats|requests)/.test(path)))
  await capture("live", "Live streams without recording or history", monitor.locator("body"))
  await monitor.goto(appURL + "/?added=all")
  await monitor.locator("#home-added").waitFor()
  assert.ok(paths.includes("/api/recently-added"))
  await capture("catalog", "Recently added stays independent of recording", monitor.locator("body"))
  await monitor.close()
}
