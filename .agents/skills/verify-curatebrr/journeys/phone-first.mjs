export default async function ({ page, capture, navigate, api, assert }) {
  const visibleTextBelowFloor = () => page.evaluate(() =>
    Array.from(document.querySelectorAll("body *")).flatMap(element => {
      if (!Array.from(element.childNodes).some(node => node.nodeType === Node.TEXT_NODE && node.textContent.trim())) return []
      if (!element.getClientRects().length || getComputedStyle(element).visibility === "hidden") return []
      const floor = element.closest(".card-tags .badge,.poster-status,.card-progress .badge") ? 10 : 11
      return parseFloat(getComputedStyle(element).fontSize) < floor ? [element.outerHTML] : []
    })
  )
  await page.setViewportSize({ width: 390, height: 844 })
  for (const screen of ["Activity", "Media servers", "Connections", "Search"]) {
    await navigate(screen)
    assert.equal(await page.title(), `${screen} · curatebrr`)
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false)
    assert.deepEqual(await visibleTextBelowFloor(), [], `${screen} respects the text floor`)
    assert.deepEqual(await page.locator("input,select,textarea").evaluateAll(elements => elements.filter(el => el.getClientRects().length && parseFloat(getComputedStyle(el).fontSize) < 16).map(el => el.outerHTML)), [])
    if (screen === "Search") {
      assert.equal(await page.locator(".catalog-workspace input,.catalog-workspace select,.catalog-workspace button").first().getAttribute("aria-label"), "Search titles")
      const field = page.getByRole("form", { name: "Catalog search" }).getByRole("searchbox")
      assert.equal(await field.getAttribute("aria-label"), "Search titles")
      assert(await field.evaluate(el => document.activeElement === el), "Search opens ready to type")
      assert.equal(await page.getByRole("searchbox").count(), 1, "Only one search box")
      assert.equal(await page.locator(".catalog-connections").count(), 0, "Single connections need no picker")
    }
    await capture(`phone-first-${screen.toLowerCase().replaceAll(" ", "-")}`, `${screen} has readable text and no overflow at 390px`)
  }
  await navigate("Media servers")
  const servers = (await api("GET", "/api/servers")).json.items
  const mismatches = (await api("GET", "/api/mismatches")).json.items.length
  const held = servers.reduce((total, server) => total + server.heldCount, 0)
  for (const server of servers) {
    const card = page.locator(".servercard").filter({ has: page.getByRole("heading", { name: server.name, exact: true }) })
    assert.equal(await card.getByRole("button", { name: "Send held refreshes now", exact: true }).count(), server.heldCount > 0 ? 1 : 0)
  }
  const silo = servers.find(server => server.kind === "silo")
  await page.locator(".servercard").filter({ has: page.getByRole("heading", { name: silo.name, exact: true }) }).getByRole("link", { name: "Connection", exact: true }).click()
  await page.waitForURL(url => url.pathname === "/connections" && url.searchParams.get("edit") === silo.id)
  const editor = page.getByRole("dialog", { name: `Edit ${silo.name}`, exact: true })
  const footerVisible = () => editor.locator(".dialogfoot").evaluate(element => {
    const rect = element.getBoundingClientRect()
    return rect.top >= 0 && rect.bottom <= innerHeight
  })
  assert.equal(await footerVisible(), true, "Next and Cancel are visible on opening the media server editor")
  await capture("phone-first-connection-editor", "Next and Cancel stay visible without scrolling at 390x844")
  await editor.locator(".dialogbody").evaluate(element => element.scrollTop = element.scrollHeight)
  assert.equal(await footerVisible(), true)
  await capture("phone-first-connection-editor-scrolled", "Only the connection editor body scrolls; the footer stays visible")
  await editor.getByRole("button", { name: "Cancel", exact: true }).click()
  const connections = (await api("GET", "/api/connections")).json
  const sonarr = connections.find(connection => connection.kind === "sonarr")
  await page.getByRole("button", { name: `Edit ${sonarr.name}`, exact: true }).click()
  const arrEditor = page.getByRole("dialog", { name: `Edit ${sonarr.name}`, exact: true })
  assert.equal(await arrEditor.getByRole("button", { name: "Save connection", exact: true }).evaluate(element => {
    const rect = element.getBoundingClientRect()
    return rect.top >= 0 && rect.bottom <= innerHeight
  }), true, "Save is visible without scrolling the arr editor")
  await capture("phone-first-arr-editor", "Save and Cancel are visible on opening the arr editor at 390x844")
  await arrEditor.getByRole("button", { name: "Cancel", exact: true }).click()
  await page.getByRole("button", { name: "More, needs attention", exact: true }).click()
  const nav = page.getByRole("dialog", { name: "Navigation", exact: true })
  assert.equal(await nav.evaluate(element => element.tagName), "DIV")
  await nav.getByRole("link", { name: `Mismatches, ${mismatches} open`, exact: true }).waitFor()
  await nav.getByRole("link", { name: `Media servers, ${held} held`, exact: true }).waitFor()
  await nav.getByRole("button", { name: "Sign out", exact: true }).waitFor()
  await capture("phone-first-drawer", "Navigation shows attention counts and Sign out in its footer")
  await page.keyboard.press("Escape")
  const more = page.getByRole("button", { name: "More, needs attention", exact: true })
  await navigate("Activity")
  await more.click()
  await nav.getByRole("link", { name: `Mismatches, ${mismatches} open`, exact: true }).click()
  await page.getByRole("heading", { name: "Mismatches", exact: true }).waitFor()
  for (const [move, heading] of [["goBack", "Activity"], ["goForward", "Mismatches"]]) {
    await more.click()
    await nav.waitFor()
    await page[move]()
    await page.getByRole("heading", { name: heading, exact: true }).waitFor()
    await nav.waitFor({ state: "hidden" })
    assert.equal(await page.evaluate(() => document.body.classList.contains("modalopen")), false, move)
    assert(await more.evaluate(button => button === document.activeElement && button.getClientRects().length > 0), move)
  }
  await navigate("Connections")
  await more.click()
  await nav.waitFor()
  await page.setViewportSize({ width: 844, height: 390 })
  await nav.waitFor({ state: "hidden" })
  assert.equal(await page.evaluate(() => document.body.classList.contains("modalopen")), false)
  await page.getByRole("button", { name: "Sign out", exact: true }).focus()
  await page.keyboard.press("Tab")
  assert(await page.evaluate(() => document.activeElement.closest(".shell") !== null), "Tab leaves the landscape rail")
  await capture("landscape-rail", "Rotation dismisses the drawer and keyboard focus can leave the rail")
  await page.setViewportSize({ width: 390, height: 844 })
  await page.getByRole("link", { name: "Skip to content", exact: true }).focus()
  await page.keyboard.press("Enter")
  assert.equal(await page.locator("main").evaluate(element => element === document.activeElement), true)
  await page.setViewportSize({ width: 1440, height: 900 })
  const topControl = async name => {
    const control = page.getByRole("button", { name, exact: true })
    assert(await control.evaluate(button => {
      const box = button.getBoundingClientRect()
      const rail = button.closest("aside").getBoundingClientRect()
      const firstLink = document.querySelector(".sidebar nav a").getBoundingClientRect()
      return box.width >= 44 && box.height >= 44 && box.top >= 0 && box.top < 32 && box.bottom <= firstLink.top &&
        box.left >= rail.left && box.right <= rail.right &&
        button.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2))
    }), name + " must have a clear 44px target at the top of the rail")
    return control
  }
  const collapse = await topControl("Collapse sidebar")
  await collapse.focus()
  await page.keyboard.press("Enter")
  const expand = await topControl("Expand sidebar")
  assert(await expand.evaluate(button => button === document.activeElement), "collapse keeps keyboard focus")
  // Watching's grey count (unknown while the seeded Plex Music outage lasts), then the two attention counts.
  const dots = await page.locator(".nav .count").evaluateAll(elements =>
    elements.map(element => [element.offsetWidth, element.offsetHeight, getComputedStyle(element).backgroundColor])
  )
  assert.deepEqual(dots.map(([width, height]) => [width, height]), [[7, 7], [7, 7], [7, 7]])
  assert.notEqual(dots[0][2], dots[1][2], "the Watching dot stays grey, not an attention colour")
  // A failed Mismatches read cannot be forced without stubbing curatebrr's own API, so measure the
  // stylesheet's failed-read dot in place of the open count: it must keep the attention colour.
  const failedDot = await page.getByRole("link", { name: `Mismatches, ${mismatches} open`, exact: true }).evaluate(link => {
    const dot = document.createElement("span")
    dot.className = "count unknown"
    link.append(dot)
    const color = getComputedStyle(dot).backgroundColor
    dot.remove()
    return color
  })
  assert.equal(failedDot, dots[1][2], "a failed Mismatches read keeps the attention colour when collapsed")
  await capture("phone-first-collapsed-desktop", "Collapsed sidebar shows attention dots and an accessible Sign out icon")
  await page.setViewportSize({ width: 768, height: 1024 })
  const mismatchLink = page.getByRole("link", { name: `Mismatches, ${mismatches} open`, exact: true })
  assert(await expand.isHidden(), "tablet uses its own labelled navigation")
  assert(await mismatchLink.locator(".nav-copy").isVisible(), "Tablet navigation keeps labels after desktop collapse")
  assert.equal(await mismatchLink.locator(".count").innerText(), String(mismatches))
  assert(await mismatchLink.locator(".count").evaluate(el => parseFloat(getComputedStyle(el).fontSize) > 0))
  await capture("phone-first-tablet-after-collapse", "Tablet navigation restores labels and counts after desktop collapse")
  await page.setViewportSize({ width: 1440, height: 900 })
  await (await topControl("Expand sidebar")).click()
  await topControl("Collapse sidebar")
  assert(await collapse.evaluate(button => button === document.activeElement), "expand keeps focus")
  assert(await mismatchLink.locator(".nav-copy").isVisible())
  await capture("phone-first-reopened-desktop", "The top control restores the full sidebar after resizing")
}
