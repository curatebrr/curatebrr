export default async function ({ page, origin, capture, navigate, assert, upstream }) {
  const active = async name => {
    const nav = page.getByRole("navigation", { name: page.viewportSize().width < 651 ? "Primary" : "Workspace navigation" })
    assert.equal(await nav.getByRole("link", { name, exact: true, includeHidden: true }).getAttribute("aria-current"), "page")
    assert.equal(await nav.locator('[aria-current="page"]').count(), 1)
  }
  for (const viewport of [{ width: 390, height: 844 }, { width: 1440, height: 900 }]) {
    await page.setViewportSize(viewport)
    if (viewport.width === 1440) {
      await page.getByRole("button", { name: "Sign out", exact: true }).click()
      await page.getByLabel("Username", { exact: true }).fill("owner")
      await page.getByLabel("Password", { exact: true }).fill("test-only-owner-password")
      await page.getByRole("button", { name: "Sign in", exact: true }).click()
    }
    await page.getByRole("heading", { name: "Home", exact: true }).waitFor()
    assert.equal(new URL(page.url()).pathname, "/")
    await active("Home")
    await capture(`home-${viewport.width}`, "Sign-in lands on Home at / with Home active")
    if (viewport.width === 390) {
      await page.getByRole("button", { name: /^More(?:, needs attention)?$/ }).click()
      await capture("home-nav-390", "The More drawer lists Discover under Home")
      await page.keyboard.press("Escape")
    }
    await page.locator('.live-status[data-live="true"]').waitFor({ state: "attached" })
    const feed = await page.locator(".live-status").elementHandle()
    const reopened = []
    const track = request => { if (new URL(request.url()).pathname === "/api/events") reopened.push(request.url()) }
    page.on("request", track)
    await navigate("Activity")
    assert.equal(new URL(page.url()).pathname, "/activity")
    await active("Activity")
    await capture(`activity-${viewport.width}`, "Activity opens at /activity with Activity active")
    page.off("request", track)
    assert(await feed.evaluate(element => element.isConnected && element.dataset.live === "true"))
    assert.deepEqual(reopened, [], "The owner feed stays open between screens")
    if (viewport.width === 390) {
      await page.getByRole("button", { name: /^More(?:, needs attention)?$/ }).click()
      await capture("activity-nav-390", "Phone navigation highlights Activity")
      await page.keyboard.press("Escape")
    }
    await page.goto("about:blank")
    const reads = ["/auth/status", "/api/recently-added", "/api/streams", "/api/plays", "/api/stats/watch", "/api/discover", "/api/events"]
    const seen = []
    const premature = []
    let authenticated = false
    const session = response => {
      if (new URL(response.url()).pathname === "/auth/status" && response.ok()) authenticated = true
    }
    const observe = request => {
      const path = new URL(request.url()).pathname
      if (!authenticated && path.startsWith("/api/")) premature.push(path)
      if (reads.includes(path)) seen.push(path)
    }
    page.on("response", session)
    page.on("request", observe)
    const catalog = page.waitForResponse(response => new URL(response.url()).pathname === "/api/discover")
    await page.goto(origin)
    await page.waitForURL(`${origin}/`)
    await page.getByRole("heading", { name: "Home", exact: true }).waitFor()
    await page.locator('[aria-labelledby="home-added"][aria-busy="false"]').waitFor()
    assert.ok((await catalog).ok(), "Discovery answered")
    page.off("request", observe)
    page.off("response", session)
    assert.deepEqual(premature, [], "No owner request precedes the session response")
    assert.equal(seen[0], "/auth/status")
    assert.deepEqual(seen.sort(), reads.sort(), "Cold Home reads each section once and opens one feed")
  }
  assert.deepEqual(upstream.requests().filter(r => r.method !== "GET"), [], "Home navigation sends no upstream writes")
}
