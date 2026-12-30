// SPDX-License-Identifier: GPL-2.0-or-later

import { proxyAuth } from "../scripts/swizzin.mjs"

const views = [["desktop", 1440, 900], ["tablet", 768, 1024], ["phone", 390, 844]]
const password = "fixture-only-password"
const people = {
  owner: { password: "test-only-owner-password", path: "/" },
  robin: { password, path: "/household" },
  quinn: { password, path: "/household" },
}
const changes = [
  ["owner", "owner"],
  ["owner", "robin"],
  ["robin", "robin"],
  ["robin", "quinn"],
  ["quinn", "owner"],
  ["owner", "sign-in"],
  ["owner", "outage"],
]
const headings = { owner: "Home", "sign-in": "Sign in", outage: "Unable to check sign-in" }

export default async function ({ page, api, origin, appURL, capture, assert }) {
  for (const username of ["robin", "quinn"]) {
    const created = await api("POST", "/api/auth/requesters", { username, password, enabled: true, movies: true })
    assert([201, 409].includes(created.status))
  }

  let turn = Promise.resolve()
  const signIn = (context, username) => {
    const response = turn.then(() =>
      context.request.post(appURL + "/auth/sign-in", {
        headers: { Origin: origin },
        data: { username, password: people[username].password },
      })
    )
    turn = response.catch(() => undefined)
    return response
  }

  async function signOut(context, [name, width, height], from, to) {
    const begin = async username => assert.equal((await signIn(context, username)).status(), 200)
    const arrived = async person => {
      if (people[person]) await tab.waitForURL(appURL + people[person].path)
      if (headings[person]) await tab.getByRole("heading", { level: 1, name: headings[person], exact: true }).waitFor()
      else await tab.locator(".household > header").getByText(person, { exact: true }).waitFor()
    }
    const tab = await context.newPage()
    await tab.setViewportSize({ width, height })
    await begin(from)
    await tab.goto(appURL + (from === "owner" ? "/account" : "/household"))
    if (from === "owner") await tab.getByText("Signed in as owner.").waitFor()
    else await arrived(from)

    await tab.evaluate(() => { window.sameDocument = true })
    const reads = []
    tab.on("request", request => reads.push(new URL(request.url()).pathname))
    let release
    const held = new Promise(resolve => { release = resolve })
    await tab.route("**/auth/status", async route => {
      await held
      if (to === "outage") await route.fulfill({ status: 503 })
      else await route.continue()
    })
    const ended = tab.waitForResponse(response => response.url().endsWith("/sign-out"))
    await tab.getByRole("button", { name: "Sign out", exact: true }).last().click()
    assert.equal((await ended).status(), 204)
    const before = reads.length
    if (people[to]) await begin(to)
    await tab.getByText("Closing session…", { exact: true }).waitFor()
    assert.equal(await tab.evaluate(() => document.body.innerText.trim()), "Closing session…")
    if (from === to) await capture(`closing-${from}-${name}`, "Only Closing session while the check runs", tab.locator("body"))
    release()
    await arrived(to)
    await tab.waitForLoadState("networkidle").catch(() => undefined)
    await capture(`${from}-to-${to}-${name}`, `${from} signs out and the page ends at ${to}`, tab.locator("body"))

    if (from === "robin" && to !== from) assert.equal((await tab.content()).includes(from), false)
    const after = reads.slice(before)
    if (to !== "owner") assert.deepEqual(after.filter(path => /\/api\/(?!household\/)/.test(path)), [])
    const checks = reads.filter(path => path.endsWith("/auth/status")).length
    assert(checks >= 1 && checks <= 3, `${checks} session checks`)
    assert.equal(await tab.evaluate(() => window.sameDocument), true)
    assert.equal(await tab.evaluate(() => document.documentElement.scrollWidth > innerWidth), false)
    await tab.close()
  }

  await Promise.all(
    views.map(async view => {
      const context = await page.context().browser().newContext({
        colorScheme: "dark",
        ignoreHTTPSErrors: true,
        httpCredentials: { ...proxyAuth, origin },
      })
      context.setDefaultTimeout(10000)
      try {
        for (const [from, to] of changes) await signOut(context, view, from, to)
      } finally {
        await context.close()
      }
    })
  )
}
