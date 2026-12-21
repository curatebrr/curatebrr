// API acceptance for replacing a Discord webhook during an active outage.
export default async function ({ api, upstream, assert }) {
  const { json: connections } = await api("GET", "/api/connections")
  const destination = connections.find(c => c.kind === "discord")
  const server = connections.find(c => c.name === "Plex Music")
  const observeOutage = async () => {
    const result = await api("POST", `/api/connections/${server.id}/test`, {})
    assert.equal(result.status, 502, result.text)
  }
  await observeOutage()
  const before = (await api("GET", `/api/connections/${server.id}`)).json
  assert.ok(before.health.unhealthy)
  const replacement = "/discord/api/webhooks/replacement/token"
  const edit = await api("PUT", `/api/connections/${destination.id}`, {
    kind: "discord", name: destination.name, url: "", credential: upstream.origin + replacement,
  })
  assert.equal(edit.status, 200, edit.text)
  await observeOutage()
  const sends = upstream.requests().filter(r => r.method === "POST" && r.path === replacement)
  assert.equal(sends.length, 1, "replacement receives exactly one active Down")
  assert.match(sends[0].body, /Media server down:/)
  assert.doesNotMatch(sends[0].body, /recovered/i)
  await observeOutage()
  assert.equal(upstream.requests().filter(r => r.method === "POST" && r.path === replacement).length, 1)
  console.log("VERIFIED Discord webhook replacement: one Down for the existing outage, no Recovered")
}
