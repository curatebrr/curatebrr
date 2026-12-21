// SPDX-License-Identifier: GPL-2.0-or-later

import { proxyAuth } from "../scripts/swizzin.mjs"

export default async function ({ page, context, origin, appURL, localURL, capture, navigate, api, assert }) {
  const secure = origin.startsWith("https:")
  const base = new URL(appURL + "/").pathname
  const outside = []
  page.on("request", request => {
    const url = new URL(request.url())
    if (url.origin === origin && !url.pathname.startsWith(base)) outside.push(url.pathname)
  })
  const cookie = (await context.cookies()).find(c => c.name === "curatebrr_session")
  assert.equal(cookie.path, base)
  assert.ok(cookie.httpOnly && cookie.sameSite === "Lax" && cookie.secure === secure)
  assert.equal((await api("GET", "/health")).json.status, "ok")
  for (const path of ["/auth/sign-in", "/api/auth/sign-out"]) {
    const refused = await context.request.post(appURL + path, { headers: { Origin: "https://other.invalid" } })
    assert.equal(refused.status(), 403)
  }
  if (secure) {
    const redirect = await context.request.get(appURL + "?from=link", { maxRedirects: 0 })
    assert.equal(redirect.status(), 301)
    assert.equal(redirect.headers().location, appURL + "/?from=link")
  }
  await navigate("Mismatches")
  await page.getByText("Live updates connected", { exact: true }).waitFor({ state: "attached" })
  const dune = (await api("GET", "/api/mismatches")).json.items.find(row => row.title === "Dune: Part Two")
  const [update, refresh] = await Promise.all([
    page.waitForResponse(appURL + "/api/mismatches"),
    api("POST", `/api/mismatches/${dune.id}/refresh`),
  ])
  assert.equal(refresh.status, 202)
  assert.equal(update.status(), 200, "SSE prompted a browser reread after another client refreshed a fixture")
  await navigate("Connections")
  await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin })
  const copy = page.getByRole("button", { name: "Copy Radarr webhook URL", exact: true })
  await copy.click()
  await page.getByText("Webhook URL copied.", { exact: true }).waitFor()
  const copied = await page.evaluate(() => navigator.clipboard.readText())
  const arr = (await api("GET", "/api/connections")).json.find(row => row.kind === "radarr")
  assert.equal(copied, appURL + "/webhooks/arr/" + arr.id)
  await capture("webhook", "Copy confirmation and the instance webhook URL", copy.locator(".."))
  const direct = new URL(copied).pathname
  const loopback = new URL(direct, localURL).href
  const hook = { username: "fixture-webhook-user", password: "fixture-webhook-password" }
  const post = (url, pair) => context.request.post(url, {
    headers: { Authorization: "Basic " + Buffer.from(pair.username + ":" + pair.password).toString("base64") },
    data: { eventType: "Test" },
  })
  if (secure) {
    const anonymous = await context.browser().newContext({ ignoreHTTPSErrors: true })
    try {
      assert.equal((await anonymous.request.get(appURL + "/")).status(), 401)
      const rejected = await anonymous.request.post(copied, {
        headers: { Authorization: "Basic " + Buffer.from(hook.username + ":" + hook.password).toString("base64") },
      })
      assert.equal(rejected.status(), 401)
      assert.equal(rejected.headers()["x-upstream"], undefined)
    } finally {
      await anonymous.close()
    }
    assert.equal((await post(copied, proxyAuth)).status(), 401)
  }
  assert.equal((await post(loopback, proxyAuth)).status(), 401)
  assert.equal((await post(loopback, hook)).status(), 204)
  await page.setViewportSize({ width: 1440, height: 900 })
  const signOut = page.waitForResponse(appURL + "/api/auth/sign-out")
  await page.locator(".sidebarfoot").getByRole("button", { name: "Sign out" }).click()
  await page.getByRole("heading", { name: "Sign in" }).waitFor()
  assert.ok((await (await signOut).headerValue("set-cookie")).includes("Path=" + base))
  assert.ok(!(await context.cookies()).some(c => c.name === "curatebrr_session"))
  assert.equal((await api("GET", "/api/auth/me")).status, 401)
  const deep = appURL + "/search?term=Arrival#content"
  await page.goto(deep)
  await page.getByLabel("Username").fill("owner")
  await page.getByLabel("Password", { exact: true }).fill("test-only-owner-password")
  await page.getByRole("button", { name: "Sign in", exact: true }).click()
  await page.waitForURL(deep)
  await page.reload({ waitUntil: "domcontentloaded" })
  await page.getByRole("heading", { name: "Search", exact: true }).waitFor()
  await page.getByText("Live updates connected", { exact: true }).waitFor({ state: "attached" })
  await page.getByText("Searching...", { exact: true }).waitFor({ state: "hidden" })
  await capture("deep-link", "Search reopened after sign-in and reload")
  for (const asset of await page.locator('link[rel="icon"], link[rel="stylesheet"], script[src], img').evaluateAll(
    nodes => nodes.map(node => node.href || node.src))) {
    if (new URL(asset).origin !== origin) continue
    assert.ok(asset.startsWith(appURL + "/"))
    const response = await context.request.get(asset)
    assert.equal(response.status(), 200)
    assert.doesNotMatch(response.headers()["content-type"], /text\/html/)
  }
  assert.deepEqual(outside, [])
}
