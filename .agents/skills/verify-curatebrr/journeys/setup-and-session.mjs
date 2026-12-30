// SPDX-License-Identifier: GPL-2.0-or-later

import { check, editGroups, saveGroups } from "./settings.mjs"

const views = [["desktop", 1440, 900], ["tablet", 768, 1024], ["phone", 390, 844]]

export default async function ({ page, context, api, appURL, capture, assert }) {
  const heading = (tab, name) => tab.getByRole("heading", { level: 1, name, exact: true }).waitFor()
  const read = async () => (await api("GET", "/api/groups")).json
  const eachView = async (tab, show) => {
    for (const [name, width, height] of views) {
      await tab.setViewportSize({ width, height })
      await show(name)
    }
  }
  const original = await read()
  const settings = structuredClone(original.settings)
  for (const [group, choice] of Object.entries(settings.groups)) {
    choice.enabled = group !== "requests"
    choice.options.recentlyAdded = false
  }
  settings.groups.playback.options.recording = false
  for (const uses of Object.values(settings.connections)) uses.refreshes = uses.recentlyAdded = false
  assert.equal((await api("PUT", "/api/groups", { settings, version: original.version })).status, 200)
  const incomplete = await read()
  assert.equal(incomplete.resolved.groups.refreshes.state, "needsSetup")
  assert.equal(incomplete.resolved.groups.playback.state, "ready")

  await page.goto("about:blank")
  const paths = []
  page.on("request", request => paths.push(new URL(request.url()).pathname))
  const closedReads = () => paths.filter(path => /\/api\/(ui\/activity|stats|requests)(\/|$)/.test(path))
  await eachView(page, async name => {
    await page.goto(appURL + "/activity?server=silo")
    await heading(page, "Needs setup")
    await page.getByText("Choose Refreshes on an Arr and a media server", { exact: false }).waitFor()
    assert.equal(await page.getByText("Turned off", { exact: true }).count(), 0)
    await capture("needs-setup-" + name, "Needs setup, the missing connections and a Connections button")
  })
  assert.deepEqual(closedReads(), [])
  assert.equal(new URL(page.url()).search, "?server=silo")
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.locator("main").getByRole("link", { name: "Connections", exact: true }).click()
  await heading(page, "Connections")
  await page.getByText("Refreshes needs setup.").waitFor()

  const form = await editGroups(page)
  await check(form, "Refreshes").uncheck()
  await saveGroups(page, form)
  await eachView(page, async name => {
    for (const path of ["activity", "stats", "requests"]) {
      await page.goto(appURL + "/" + path)
      await heading(page, "Turned off")
      if (path === "activity") await capture("turned-off-" + name, "A page the owner switched off still says Turned off")
    }
  })
  assert.deepEqual(closedReads(), [])
  const off = await read()
  assert.equal((await api("PUT", "/api/groups", { settings: original.settings, version: off.version })).status, 200)

  await eachView(page, async name => {
    await page.goto(appURL + "/activity?server=silo")
    await heading(page, "Activity")
    await page.route("**/api/groups", route => route.fulfill({ status: 503 }))
    await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")))
    const reload = page.getByRole("button", { name: "Settings unavailable. Reload", exact: true })
    await reload.waitFor()
    assert.equal(new URL(page.url()).pathname, "/activity")
    await capture("outage-" + name, "A settings failure keeps the page address and offers Reload")
    await page.unroute("**/api/groups")
    await reload.click()
    await heading(page, "Activity")
  })

  const bookmark = "/activity?server=silo#latest"
  const messages = tab => tab.evaluate(() => {
    window.shown = []
    const record = () => {
      const text = document.body.innerText
      for (const message of ["Settings unavailable", "Turned off", "Needs setup", "Unable to check sign-in"])
        if (text.includes(message) && !window.shown.includes(message)) window.shown.push(message)
    }
    new MutationObserver(record).observe(document.body, { childList: true, subtree: true, characterData: true })
  })
  const signIn = async tab => {
    await tab.getByLabel("Username", { exact: true }).fill("owner")
    await tab.getByLabel("Password", { exact: true }).fill("test-only-owner-password")
    await tab.getByRole("button", { name: "Sign in", exact: true }).click()
    await heading(tab, "Activity")
  }
  for (const [name, width, height] of views) {
    await page.setViewportSize({ width, height })
    for (const live of [false, true]) {
      const tab = await context.newPage()
      if (!live) await tab.addInitScript(() => { window.EventSource = undefined })
      await tab.setViewportSize({ width, height })
      await tab.goto(appURL + bookmark)
      await heading(tab, "Activity")
      if (live) await tab.getByText("Live updates connected").waitFor({ state: "attached" })
      await messages(tab)
      await tab.route("**/auth/status", async route => {
        await new Promise(resolve => setTimeout(resolve, 1500))
        await route.continue()
      })
      const ended = await context.request.post(appURL + "/api/auth/sign-out", { headers: { Origin: appURL } })
      assert.equal(ended.status(), 204)
      await tab.evaluate(() => document.dispatchEvent(new Event("visibilitychange")))
      await tab.waitForURL(url => url.pathname === "/sign-in")
      await tab.locator(".workspace").waitFor({ state: "detached", timeout: 1000 })
      assert.equal(await tab.getByRole("heading", { name: "Sign in", exact: true }).count(), 0)
      await heading(tab, "Sign in")
      const address = new URL(tab.url())
      assert.equal(address.pathname, "/sign-in")
      assert.equal(address.searchParams.get("returnTo"), bookmark)
      assert.deepEqual(await tab.evaluate(() => window.shown), [])
      assert.equal(await tab.evaluate(() => document.documentElement.scrollWidth > innerWidth), false)
      if (!live) await capture("expired-" + name, "Sign in with the return path kept", tab.locator("body"))
      await tab.unroute("**/auth/status")
      await signIn(tab)
      assert.equal(tab.url(), appURL + bookmark)
      if (!live) await capture("returned-" + name, "The same Activity page after signing in", tab.locator("body"))
      await tab.close()
      await page.goto(appURL + "/account")
    }
  }
}
