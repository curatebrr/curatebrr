// Media servers: unhealthy Plex refuses to send held work; healthy Silo sends
// its quiet held refresh as one targeted scan.
// Precondition: `verify.mjs fixture quiet-held "/server/library/Movies/Manual Held Proof"` before driving.
export default async function ({ page, capture, navigate, api, upstream, assert, until }) {
  const folder = "/server/library/Movies/Manual Held Proof"
  const scans = () => upstream.requests().filter(request => request.path === "/silo/api/v2/scan")
  await navigate("Media servers")
  const card = name =>
    page.locator(".servercard").filter({ has: page.getByRole("heading", { name, exact: true }) })
  const plexSend = card("Plex Music").getByRole("button", { name: "Send held refreshes now", exact: true })
  assert.equal(await plexSend.isDisabled(), true, "Unhealthy Plex cannot send held work")
  const { json: connections } = await api("GET", "/api/connections")
  const plex = connections.find(connection => connection.name === "Plex Music")
  const silo = connections.find(connection => connection.name === "Silo")
  assert.equal((await api("POST", `/api/servers/${plex.id}/send-held`)).status, 409, "Backend refuses too")
  const send = card("Silo").getByRole("button", { name: "Send held refreshes now", exact: true })
  await until(() => send.isEnabled(), "Quiet held work on healthy Silo is sendable; run the quiet-held fixture first")
  await capture("servers-held-390", "Silo has sendable held work; Plex Music is unhealthy and disabled")
  const before = scans().length
  const sent = page.waitForResponse(
    r => new URL(r.url()).pathname === `/api/servers/${silo.id}/send-held` && r.request().method() === "POST"
  )
  await send.click()
  assert.equal((await sent).status(), 202)
  await until(() => scans().length === before + 1, "Exactly one Silo scan for the held folder")
  assert.equal(JSON.parse(scans().at(-1).body).path, folder)
  await until(
    async () => (await api("GET", "/api/servers")).json.items.find(item => item.id === silo.id).readyCount === 0,
    "Silo has no ready held work after sending"
  )
  await capture("servers-held-sent-390", "Held work sent; Silo ready count is zero")
}
