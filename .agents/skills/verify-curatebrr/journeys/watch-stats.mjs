// SPDX-License-Identifier: GPL-2.0-or-later

// Run `fixture watching` first. Drives Play stats at 390px, 768px and 1440px through the
// period, group by, show and split controls, the Split by menu from the keyboard and
// the pointer, a type filter that turns a split off, and a filter with no plays. Every chart must carry a label and every bar a title.
// The address preserves the choices. Only background polls and artist artwork may read a media server.
export default async function ({ page, navigate, capture, api, upstream, assert, until }) {
  const stats = async search => (await api("GET", `/api/stats/watch?${search}&tz=UTC`)).json
  const charts = async () => {
    const labels = await page.locator(".stats-chart .chart-plot svg").evaluateAll(svgs => svgs.map(svg => svg.getAttribute("aria-label")))
    assert(labels.length >= 3, "the page shows its charts")
    assert.equal(labels.length, await page.locator(".stats-chart").count(), "every chart has one labelled plot")
    for (const label of labels) assert(label?.trim(), "a chart without a label")
    const untitled = await page.locator(".stats-chart .chart-plot svg g").evaluateAll(bars => bars.filter(bar => !bar.querySelector("title")?.textContent).length)
    assert.equal(untitled, 0, "a bar without a title")
    const collisions = await page.locator(".stats-axis").evaluateAll(axes => axes.flatMap(axis => {
      const dates = [...axis.querySelectorAll("span")].filter(span => span.offsetWidth > 0)
      return dates.filter((date, i) => i && dates[i - 1].getBoundingClientRect().right > date.getBoundingClientRect().left).map(date => date.textContent)
    }))
    assert.deepEqual(collisions, [], "chart labels do not overlap")
    return labels
  }
  const group = name => page.getByRole("group", { name, exact: true })
  const pick = async (groupName, button) => {
    await group(groupName).getByRole("button", { name: button, exact: true }).click()
    await page.locator(".stats-body:not(.stale)").waitFor()
  }
  const reasons = async () => (await page.locator(".stats-why li").allTextContents()).map(text => text.trim())
  const splitBy = page.getByRole("combobox", { name: "Split by", exact: true })
  const menu = page.getByRole("listbox", { name: "Split by", exact: true })
  const closed = async () => until(async () => (await splitBy.getAttribute("aria-expanded")) === "false", "the Split by menu closes")
  const chooseSplit = async (name, value) => {
    await splitBy.click()
    await menu.getByRole("option", { name, exact: true }).click()
    await closed()
    await until(async () => (new URL(page.url()).searchParams.get("split") ?? "none") === value, `split ${value} in the address`)
    await until(async () => (await splitBy.textContent()).trim() === name, `Split by reads ${name}`)
    await page.locator(".stats-body:not(.stale)").waitFor()
  }
  // Sign-in lands on Home, whose catalog reads can outlast the heading.
  await page.locator('[aria-labelledby="home-added"][aria-busy="false"]').waitFor()
  const before = upstream.requests().length

  for (const width of [390, 768, 1440]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : width === 768 ? 1024 : 900 })
    await page.goto(new URL("/discover", page.url()).href)
    await page.getByRole("heading", { name: "Discover", exact: true }).waitFor()
    await navigate("Play stats")
    await page.getByText("Most streams at once", { exact: true }).waitFor()
    const all = await stats("period=30d")
    assert(all.plays > 0, "the fixture has plays in 30 days")
    assert.equal(await page.locator(".stat .value").first().textContent(), all.plays.toLocaleString("en-US"))
    console.log("30 days", width, JSON.stringify(await charts()))
    const box = async selector => page.locator(selector).first().boundingBox()
    const [titles, viewers] = [await box("section[aria-labelledby=stats-titles]"), await box("section[aria-labelledby=stats-viewers]")]
    if (width === 1440) {
      assert.equal(titles.y + titles.height, viewers.y + viewers.height, "paired cards end at one height")
      const [groupLabel, splitLabel] = [await box(".stats-tool .stats-tool-label"), await box(".stats-split .stats-tool-label")]
      assert.equal(splitLabel.y, groupLabel.y, "Split by lines up with Group by")
      const [groupButton, trigger] = [await box(".stats-tools .stats-seg .btn"), await box(".stats-menu-trigger")]
      assert.equal(trigger.y, groupButton.y, "the Split by menu sits on the Group by line")
      assert.equal(trigger.height, groupButton.height, "the Split by menu is as tall as Group by")
    } else {
      const trigger = await box(".stats-menu-trigger")
      assert(trigger.height >= 44, "the Split by menu is a 44px touch target")
    }
    await capture(`default-${width}`, `30 days by day: tiles, plays per day, top titles and viewers, hour, weekday, platform and play method at ${width}px`)

    const chart = page.locator(".stats-chart").first()
    const plot = await box(".chart-plot")
    assert(plot.y >= 0 && plot.y + plot.height <= (width === 390 ? (await page.locator(".tabbar").boundingBox()).y : page.viewportSize().height), "the complete trend is visible on entry")
    const slider = chart.getByRole("slider")
    await slider.focus()
    await page.keyboard.press("Home")
    await page.keyboard.press("ArrowRight")
    const second = await chart.locator("svg g title").nth(1).textContent()
    assert.equal(await slider.getAttribute("aria-valuetext"), second)
    assert.equal(await chart.locator(".chart-value").innerText(), second)
    await chart.getByRole("button", { name: /^Previous bar/ }).click()
    assert.equal(await slider.getAttribute("aria-valuetext"), await chart.locator(".chart-plot svg g title").first().textContent())
    await chart.getByRole("button", { name: /^Next bar/ }).click()
    assert.equal(await slider.getAttribute("aria-valuetext"), second)
    await splitBy.focus()
    await page.keyboard.press("ArrowDown")
    await menu.waitFor()
    const options = await menu.getByRole("option").evaluateAll(items =>
      items.map(item => ({ name: item.getAttribute("aria-labelledby") && document.getElementById(item.getAttribute("aria-labelledby")).textContent, off: item.getAttribute("aria-disabled") === "true", selected: item.getAttribute("aria-selected") === "true" }))
    )
    console.log("split options", width, JSON.stringify(options))
    assert.deepEqual(options.map(option => option.name), ["None", "Media type", "Media server", "User"])
    assert(options[0].selected, "None is the selected split")
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)
    assert.equal(overflow, 0, "the open Split by menu overflows the page")
    const menuBox = await menu.boundingBox()
    assert(menuBox.x >= 0 && menuBox.x + menuBox.width <= width, "the Split by menu fits the viewport")
    const tabbar = width === 390 ? (await page.locator(".tabbar").boundingBox()).y : page.viewportSize().height
    assert(menuBox.y >= 0 && menuBox.y + menuBox.height <= tabbar, "the open Split by menu sits under the tab bar or off screen")
    if (width === 390) for (const height of await menu.getByRole("option").evaluateAll(items => items.map(item => item.getBoundingClientRect().height)))
      assert(height >= 44, "a Split by option under 44px")
    await capture(`split-menu-${width}`, `Split by menu open from the keyboard on None at ${width}px`, page.locator(".stats-span2"))
    await page.keyboard.press("Escape")
    await closed()
    assert(await splitBy.evaluate(element => element === document.activeElement), "Escape returns focus to Split by")
    for (const option of options.filter(option => !option.off))
      await chooseSplit(option.name, { None: "none", "Media type": "type", "Media server": "server", User: "viewer" }[option.name])
    await chooseSplit("None", "none")

    await pick("Period", "7 days")
    await until(async () => new URL(page.url()).searchParams.get("period") === "7d", "period in the address")
    await until(async () => (await reasons()).length === 2, "week and month turn off")
    assert.deepEqual(await reasons(), [
      "Week is off. Week needs 30 days to 1 year.",
      "Month is off. Month needs 90 days or more.",
    ])
    assert(await group("Group by").getByRole("button", { name: "Month", exact: true }).isDisabled())
    await capture(`7d-${width}`, `7 days: Week and Month off with their reasons at ${width}px`)

    await pick("Period", "90 days")
    await pick("Group by", "Week")
    await pick("Show", "Duration")
    await chooseSplit("Media type", "type")
    const address = Object.fromEntries(new URL(page.url()).searchParams)
    assert.deepEqual(address, { period: "90d", group: "week", show: "hours", split: "type" })
    await page.getByRole("heading", { name: /^Play duration per week/ }).waitFor()
    const legend = page.getByRole("list", { name: "Series", exact: true })
    await until(async () => /TV/.test(await legend.textContent()) && /Movies/.test(await legend.textContent()), "the legend names each media type")
    console.log("90 days by type", width, JSON.stringify(await charts()))
    const segments = page.locator(".stats-span2 .stats-chart .chart-plot svg rect:not(.chart-zero)")
    assert(await segments.count() > 0, "the split chart draws segments")
    const separators = await segments.evaluateAll(rects => {
      const luminance = color => {
        const [r, g, b] = color.match(/\d+/g).map(channel => {
          const value = Number(channel) / 255
          return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4
        })
        return 0.2126 * r + 0.7152 * g + 0.0722 * b
      }
      const background = getComputedStyle(document.body).backgroundColor
      return rects.map(rect => {
        const { stroke, strokeWidth, strokeOpacity, vectorEffect, fill } = getComputedStyle(rect)
        const contrast = (luminance(fill) + 0.05) / (luminance(background) + 0.05)
        return { matches: stroke === background, strokeWidth, strokeOpacity, vectorEffect, contrast }
      })
    })
    for (const separator of separators) {
      assert(separator.matches, "split separators use the neutral page background")
      assert.equal(separator.strokeWidth, "1px")
      assert.equal(separator.strokeOpacity, "1")
      assert.equal(separator.vectorEffect, "non-scaling-stroke")
      assert(separator.contrast >= 3, "the divider needs 3:1 contrast against each adjacent series")
    }
    await capture(`90d-week-hours-type-${width}`, `90 days, by week, hours, split by media type with its legend at ${width}px`)

    await chooseSplit("User", "viewer")
    const byViewer = await stats("period=90d&group=week&show=hours&split=viewer")
    await until(async () => /Everyone else|Mara/.test(await legend.textContent()), "the legend names viewers")
    const named = (await legend.locator("li").allTextContents()).map(text => text.replace(/\s+[\d.,]+ h$/, ""))
    assert.equal(named.length, byViewer.chart.series.length)
    assert.equal(new Set(named).size, named.length, "two viewers in the legend share a label")
    if (byViewer.chart.series.at(-1).key === "others") assert.equal(named.at(-1), "Everyone else")
    console.log("viewer legend", JSON.stringify(named))
    await capture(`90d-viewer-${width}`, `90 days by viewer at ${width}px`)

    await page.getByLabel("Media type", { exact: true }).selectOption("episode")
    await until(async () => new URL(page.url()).searchParams.get("type") === "episode", "type in the address")
    await page.locator(".stats-body:not(.stale)").waitFor()
    await until(async () => (await reasons()).length === 1, "the media type split turns off")
    assert.deepEqual(await reasons(), ["Media type split is off. Media type is set to TV."])
    await capture(`tv-only-${width}`, `TV only: the media type split is off with its reason at ${width}px`)
    await splitBy.click()
    const off = menu.getByRole("option", { name: "Media type", exact: true })
    assert.equal(await off.getAttribute("aria-disabled"), "true", "the media type split is off under a TV filter")
    assert.equal((await off.locator("small").textContent()).trim(), "Media type is set to TV. Choose All media to split by type.")
    const splitBefore = new URL(page.url()).searchParams.get("split")
    // Playwright will not click an aria-disabled option; a person can still tap it.
    await off.click({ force: true })
    assert(await menu.isVisible(), "choosing an off split closes the menu")
    assert.equal(new URL(page.url()).searchParams.get("split"), splitBefore, "an off split went into the address")
    await capture(`split-menu-off-${width}`, `TV only: Split by menu open, Media type off with its reason at ${width}px`, page.locator(".stats-span2"))
    await page.mouse.click(5, 5)
    await closed()

    await page.getByLabel("Media type", { exact: true }).selectOption("other")
    await page.getByRole("heading", { name: "No plays in the last 90 days", exact: true }).waitFor()
    await capture(`empty-${width}`, `A filter with no plays: empty range with Clear filters at ${width}px`)
    await page.getByRole("button", { name: "Clear filters", exact: true }).click()
    await page.getByText("Most streams at once", { exact: true }).waitFor()
  }

  const sent = upstream.requests().slice(before)
  // The recorder's session and play history polls, the Plex identity check and the health monitor's
  // library and system reads run in the background. The artist ranking also reads the named artist.
  const background = /\/(admin\/sessions|status\/sessions|status\/sessions\/history\/all|identity|library\/sections|system\/info)$/
  const media = sent.filter(
    request => /^\/(silo|plex)/.test(request.path) && (request.method !== "GET" || !(background.test(request.path) ||
      (request.path === "/plex-watch/library/sections/music/all" && new URLSearchParams(request.query).get("title") === "Radiohead")))
  )
  assert.deepEqual(media, [], "Play stats sent a request to a media server")
  assert.deepEqual(sent.filter(request => request.unexpected), [])
}
