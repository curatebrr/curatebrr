// SPDX-License-Identifier: GPL-2.0-or-later

// Album refreshes owed across a pause. Run `fixture album-import` first, with
// `start --quiet-period 12s` so each pause lands before the folder is sent.
import { execFileSync } from "node:child_process"
import { readFileSync } from "node:fs"
import path from "node:path"
import { fileURLToPath } from "node:url"

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../..")
const folder = name => `/server/library/Music/Fixture Artist/${name}`
const group = n => `44444444-4444-4444-8444-${String(n).padStart(12, "0")}`

export default async function ({ page, appURL, api, upstream, assert, wait, until, restart, capture }) {
  const { json: connections } = await api("GET", "/api/connections")
  const lidarr = connections.find(c => c.name === "Music imports")
  const server = connections.find(c => c.name === "Plex Albums")
  const silo = connections.find(c => c.name === "Silo")
  assert.ok(lidarr && server && silo, "run `fixture album-import` first")
  const { version, settings } = (await api("GET", "/api/groups")).json
  settings.groups.refreshes.options.confirmation = false
  // Pausing the only selected server stops the group, so nothing would be held.
  settings.connections[silo.id].refreshes = true
  const saved = await api("PUT", "/api/groups", { version, settings })
  assert.equal(saved.status, 200, saved.text)
  await page.setViewportSize({ width: 1440, height: 900 })

  const instance = JSON.parse(readFileSync(path.join(ROOT, ".evidence/verify/instance.json"), "utf8"))
  const queued = (table, name) =>
    Number(
      execFileSync(
        "sqlite3",
        ["-readonly", "-cmd", ".timeout 10000", path.join(instance.scratch, "curatebrr.db"),
          `SELECT COUNT(*) FROM ${table} WHERE folder = '${folder(name)}'`],
        { encoding: "utf8" }
      )
    )
  const count = name =>
    upstream
      .requests()
      .filter(r => r.path === "/plex-music/library/sections/4/refresh")
      .filter(r => new URLSearchParams(r.query).get("path") === folder(name)).length
  upstream.route("GET /plex-music/library/sections/4/refresh", 200, {})
  upstream.route("GET /plex-music/library/sections", 200, {
    MediaContainer: {
      Directory: server.libraries.map(l => ({ key: l.id, title: l.name, type: l.type, Location: l.paths.map(p => ({ path: p })) })),
    },
  })
  const album = (installation, n, present) =>
    upstream.route(
      `GET /${installation}/api/v1/album?foreignAlbumId=${group(n)}`,
      200,
      present ? [{ id: n, title: `Album ${n}`, foreignAlbumId: group(n) }] : []
    )
  const imported = async (installation, name, n) => {
    album(installation, n, true)
    const response = await fetch(`${appURL}/webhooks/arr/${lidarr.id}`, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Authorization: `Basic ${Buffer.from("fixture-webhook-user:fixture-webhook-password").toString("base64")}`,
      },
      body: JSON.stringify({
        eventType: "Download",
        artist: { id: 7, name: "Fixture Artist", path: "/server/library/Music/Fixture Artist", mbId: group(900) },
        album: { id: n, title: `Album ${n}`, mbId: group(n) },
        trackFiles: [{ id: n, path: `${folder(name)}/${n}.flac`, size: 1000 + n }],
        isUpgrade: false,
      }),
    })
    assert.equal(response.status, 204, `import ${n} accepted`)
  }
  const edit = async (name, change) => {
    await page.goto(`${appURL}/connections`)
    await page.getByRole("button", { name: `Edit ${name}`, exact: true }).click()
    const dialog = page.getByRole("dialog")
    await change(dialog)
    const next = dialog.getByRole("button", { name: "Next: select libraries", exact: true })
    if (await next.count()) await next.click()
    await dialog.getByRole("button", { name: "Save connection", exact: true }).click()
    await dialog.waitFor({ state: "hidden" })
  }
  const pause = async paused => {
    await edit(server.name, d => d.getByRole("checkbox", { name: "Pause", exact: true }).setChecked(paused))
    const { json } = await api("GET", "/api/groups")
    assert.equal(json.settings.connections[server.id].paused, paused)
  }
  const settled = name => until(() => !queued("refresh_held", name) && !queued("refresh_pending", name), `${name} settled`, 60_000)
  const held = name => until(() => queued("refresh_held", name) === 1 && !queued("refresh_pending", name), `${name} held`, 60_000)

  // One folder loses its owed album. The control keeps it.
  await imported("lidarr", "Accepted", 1)
  await imported("lidarr", "Control", 2)
  await settled("Accepted")
  await settled("Control")
  assert.deepEqual([count("Accepted"), count("Control")], [1, 1], "first albums refreshed once")
  await imported("lidarr", "Accepted", 3)
  await imported("lidarr", "Control", 4)
  await pause(true)
  await held("Accepted")
  await held("Control")
  await capture("server-paused", "Plex Albums is paused with album work held")
  album("lidarr", 3, false)
  await pause(false)
  await settled("Accepted")
  await settled("Control")
  const accepted = count("Accepted") - 1
  const control = count("Control") - 1

  // The held album belongs to an installation that is then replaced.
  await imported("lidarr", "Replaced", 5)
  await pause(true)
  await held("Replaced")
  await edit(lidarr.name, async d => {
    await d.getByLabel("URL", { exact: true }).fill(lidarr.url.replace(/\/lidarr$/, "/lidarr-two"))
    const key = d.getByLabel("API key", { exact: true })
    await key.fill("fixture-second-key")
    await d.getByLabel("Webhook username", { exact: true }).fill("fixture-webhook-user")
    await d.getByLabel("Webhook password", { exact: true }).fill("fixture-webhook-password")
  })
  await imported("lidarr-two", "Replaced", 6)
  album("lidarr-two", 6, false)
  await restart()
  assert.equal(count("Replaced"), 0, "nothing sent during the pause")
  await pause(false)
  await settled("Replaced")
  await wait(3000)
  await capture("server-resumed", "Plex Albums is running again")
  const replaced = count("Replaced")
  const asked = upstream.requests().filter(r => r.path === "/lidarr-two/api/v1/album" && r.query.includes(group(5))).length

  const result = { accepted, control, replaced, asked }
  for (const r of upstream.requests().filter(r => /\/api\/v1\/album$|sections\/4\/refresh$/.test(r.path)))
    console.log(`  ${r.method} ${r.path}${r.query} -> ${r.status}`)
  console.log(`album-owed: refreshes after resume ${JSON.stringify(result)}`)
  assert.deepEqual(result, { accepted: 0, control: 1, replaced: 1, asked: 0 })
}
