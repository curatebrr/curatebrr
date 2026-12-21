// Visit every workspace screen at phone, tablet and desktop width on the seeded instance.
export default async function ({ page, capture, navigate, assert }) {
  const screens = ["Home", "Activity", "Mismatches", "Media servers", "Connections", "Discover", "Search", "Requests", "Playing", "Play stats", "Users", "Account"]
  for (const viewport of [
    { width: 1440, height: 900 },
    { width: 1280, height: 900 },
    { width: 768, height: 1024 },
    { width: 390, height: 844 },
  ]) {
    await page.setViewportSize(viewport)
    for (const screen of screens) {
      await navigate(screen)
      assert.equal(await page.title(), `${screen} · curatebrr`)
      if (screen === "Activity") assert.ok((await page.locator(".activityrow").count()) > 0, "Seeded activity rows render")
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false, `${screen} fits ${viewport.width}px`)
      await capture(`${screen.toLowerCase().replaceAll(" ", "-")}-${viewport.width}`, `${screen} renders at ${viewport.width}px`)
    }
  }
}
