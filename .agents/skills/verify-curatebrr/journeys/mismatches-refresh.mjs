// Mismatches: a rejected refresh keeps the mismatch, a one-title refresh sends
// exactly one Silo scan for that folder, and Check now reads without refreshing.
export default async function ({ page, capture, navigate, api, upstream, assert, until }) {
  const scans = () => upstream.requests().filter(request => request.path === "/silo/api/v2/scan")
  await navigate("Mismatches")
  const dune = page.locator(".mismatch").filter({ has: page.getByRole("heading", { name: "Dune: Part Two", exact: true }) })
  await dune.waitFor()
  await capture("mismatches-390", "Seeded Dune: Part Two mismatch with Refresh now")
  const { json: before } = await api("GET", "/api/mismatches")
  const item = before.items.find(entry => entry.title === "Dune: Part Two")
  assert.ok(item, "Dune: Part Two is a stored mismatch")
  const refreshPath = `/api/mismatches/${item.id}/refresh`
  const dialogRefresh = page.getByRole("dialog").getByRole("button", { name: "Refresh now", exact: true })

  upstream.route("POST /silo/api/v2/scan", 403, { error: "verify rejection" })
  await dune.getByRole("button", { name: "Refresh now", exact: true }).click()
  await capture("refresh-confirm-390", "Refresh now asks for confirmation")
  let response = page.waitForResponse(r => new URL(r.url()).pathname === refreshPath && r.request().method() === "POST")
  await dialogRefresh.click()
  assert.equal((await response).status(), 502, "A rejected Silo scan surfaces as 502")
  await page.getByRole("dialog").getByRole("alert").waitFor()
  await capture("refresh-rejected-390", "Rejected refresh shows one alert and keeps the dialog")
  assert.ok((await api("GET", "/api/mismatches")).json.items.some(entry => entry.id === item.id), "Mismatch retained")

  upstream.clearRoutes()
  const scansBefore = scans().length
  response = page.waitForResponse(r => new URL(r.url()).pathname === refreshPath && r.request().method() === "POST")
  await dialogRefresh.click()
  assert.equal((await response).status(), 202)
  await page.getByRole("dialog").waitFor({ state: "hidden" })
  await until(() => scans().length === scansBefore + 1, "Exactly one Silo scan follows the accepted refresh")
  assert.equal(JSON.parse(scans().at(-1).body).path, "/server/library/Movies/Dune Part Two")
  await capture("refresh-sent-390", "Dialog closed after the accepted targeted refresh")

  const catalogReads = () => upstream.requests().filter(request => request.path === "/silo/api/v2/catalog").length
  const catalogBefore = catalogReads()
  const scansBeforeCompare = scans().length
  response = page.waitForResponse(r => new URL(r.url()).pathname === "/api/compare" && r.request().method() === "POST")
  await page.getByRole("button", { name: "Check now", exact: true }).click()
  assert.equal((await response).status(), 202)
  await until(() => catalogReads() > catalogBefore, "Check now reads the Silo catalog")
  await until(async () => (await api("GET", "/api/mismatches")).json.lastCompare !== null, "Compare completion is stored")
  assert.equal(scans().length, scansBeforeCompare, "Check now sends no refresh")
  await page.reload({ waitUntil: "domcontentloaded" })
  await page.getByRole("heading", { name: "Mismatches", exact: true }).waitFor()
  await page.getByText("Loading...", { exact: true }).waitFor({ state: "hidden" })
  await capture("after-check-now-390", "Mismatches after a read-only compare")
}
