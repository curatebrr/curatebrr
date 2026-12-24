// SPDX-License-Identifier: GPL-2.0-or-later

import { execFileSync } from "node:child_process"
import { randomBytes } from "node:crypto"
import { once } from "node:events"
import { readFileSync, readdirSync } from "node:fs"
import { createServer } from "node:http"
import { selectGroups } from "./settings.mjs"

// Real Jellyfin and Emby. features/connections.md has the commands.
const project = process.env.SERVERS_COMPOSE_PROJECT ?? "curatebrr-servers-e2e"
const targets = {
  jellyfin: process.env.JELLYFIN_URL ?? "http://127.0.0.1:28096",
  emby: process.env.EMBY_URL ?? "http://127.0.0.1:28097",
}
const names = { jellyfin: "Jellyfin", emby: "Emby" }
const library = { Movies: ["Night Train (2020)", "Paper Moons (2021)", "River Song (2019)"], Private: ["Family Tape (2018)"] }
const SECONDS = 10_000_000
const plain = title => title.replace(/ \(\d{4}\)$/, "")

function makeMedia() {
  const files = Object.entries(library).flatMap(([folder, titles]) => titles.map(title => `/media/${folder}/${title}/${title}.webm`))
  const script = [
    ...files.map(file => `mkdir -p "$(dirname "${file}")"`),
    `/usr/lib/jellyfin-ffmpeg/ffmpeg -v error -y -f lavfi -i testsrc2=size=320x180:rate=5 -t 300 -c:v libvpx -b:v 60k -deadline realtime -cpu-used 8 "${files[0]}"`,
    ...files.slice(1).map(file => `cp "${files[0]}" "${file}"`),
  ].join(" && ")
  execFileSync("docker", ["compose", "-p", project, "exec", "-T", "jellyfin", "sh", "-c", script])
}

function client(kind) {
  return async (path, { method, body, token, device = "setup", raw } = {}) => {
    // A raw check sends only the token, because Jellyfin renames a device to match other headers.
    const identity = "MediaBrowser " + (raw && token ? "" : `Client="Lab", Device="${device}", DeviceId="${device}", Version="1", `)
    const reply = await fetch(targets[kind] + path, {
      method: method ?? (body ? "POST" : "GET"),
      headers: {
        ...(kind === "jellyfin"
          ? { Authorization: identity + `Token="${token ?? ""}"` }
          : { ...(raw && token ? {} : { "X-Emby-Authorization": identity }), ...(token ? { "X-Emby-Token": token } : {}) }),
        ...(body ? { "Content-Type": "application/json" } : {}),
      },
      body: body && JSON.stringify(body),
      signal: AbortSignal.timeout(15_000),
    })
    const text = await reply.text()
    if (raw) return reply.status
    if (!reply.ok) throw new Error(`${kind} ${path} answered ${reply.status}`)
    return text.startsWith("{") || text.startsWith("[") ? JSON.parse(text) : undefined
  }
}

async function prepare(kind, until) {
  const call = client(kind)
  const secret = randomBytes(18).toString("base64url")
  const signIn = (name, device, password = secret) =>
    call("/Users/AuthenticateByName", { device, body: { Username: name, Pw: password } })
  await until(async () => (await call("/System/Info/Public", { raw: true }).catch(() => 0)) === 200, kind + " start", 60_000)
  const locale = { UICulture: "en-US", MetadataCountryCode: "US", PreferredMetadataLanguage: "en" }
  await until(async () => (await call("/Startup/Configuration", { body: locale, raw: true })) < 300, kind + " setup", 60_000)
  await call("/Startup/User")
  await call("/Startup/User", { body: { Name: "keeper", Password: secret } })
  await call("/Startup/Complete", { method: "POST" })
  const setPassword = (user, token) => call(`/Users/${user}/Password`, { token, body: { Id: user, CurrentPw: "", NewPw: secret } })
  const owner = await signIn("keeper", "setup")
  const token = owner.AccessToken
  for (const name of Object.keys(library)) {
    const path = "/media/" + name
    await call(`/Library/VirtualFolders?name=${name}&collectionType=movies&refreshLibrary=false`, {
      token,
      body: { Name: name, CollectionType: "movies", RefreshLibrary: false, Paths: [path],
        LibraryOptions: { PathInfos: [{ Path: path }], EnableInternetProviders: false, TypeOptions: [{ Type: "Movie", MetadataFetchers: [], ImageFetchers: [] }] } },
    })
  }
  for (const name of ["Mara", "Soren"]) {
    const user = await call("/Users/New", { token, body: { Name: name, Password: secret } })
    if (kind === "emby") await setPassword(user.Id, token)
  }
  await call("/Library/Refresh", { token, method: "POST" })
  let items
  await until(async () => {
    items = (await call(`/Users/${owner.User.Id}/Items?Recursive=true&IncludeItemTypes=Movie`, { token })).Items
    return items.length === 4 && items.every(item => item.RunTimeTicks)
  }, kind + " library scan")
  const folders = (await call("/Library/VirtualFolders", { token })).map(({ Name, ItemId, Guid }) => ({ Name, id: Guid ?? ItemId }))
  return { kind, call, secret, signIn, token, items, folders }
}

// Watches the logins curatebrr opens so the journey can prove which ones end.
async function relay(kind) {
  const logins = []
  const calls = []
  const state = { refuseSignOut: false }
  const server = createServer(async (request, response) => {
    const chunks = []
    for await (const chunk of request) chunks.push(chunk)
    const headers = { ...request.headers }
    if (state.refuseSignOut && request.url.endsWith("/Sessions/Logout")) return response.writeHead(503).end()
    for (const name of ["host", "connection", "accept-encoding", "content-length"]) delete headers[name]
    const reply = await fetch(targets[kind] + request.url, { method: request.method, headers, body: chunks.length ? Buffer.concat(chunks) : undefined })
    const body = Buffer.from(await reply.arrayBuffer())
    const path = new URL(request.url, "http://relay").pathname
    calls.push({ method: request.method, path, status: reply.status })
    if (path.endsWith("/Users/AuthenticateByName") && reply.ok) logins.push(JSON.parse(body).AccessToken)
    response.writeHead(reply.status, { "Content-Type": reply.headers.get("content-type") ?? "text/plain" }).end(reply.status === 204 ? undefined : body)
  })
  server.listen(0, "127.0.0.1")
  await once(server, "listening")
  return { url: `http://127.0.0.1:${server.address().port}`, logins, calls, state, close: () => server.close() }
}

export default async function ({ page, appURL, api, capture, navigate, assert, until }) {
  makeMedia()
  const labs = await Promise.all(Object.keys(targets).map(kind => prepare(kind, until)))
  const button = (name, scope = page) => scope.getByRole("button", { name, exact: true })
  const dialog = page.getByRole("dialog")
  const field = name => dialog.getByLabel(name, { exact: true })
  const shoot = async (label, expected, locator) => {
    for (const width of [1440, 1280, 768, 390]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
      await capture(`${label}-${width}`, expected, locator)
    }
    await page.setViewportSize({ width: 1440, height: 900 })
  }
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.getByRole("heading", { name: "What should curatebrr do?" }).waitFor()
  await selectGroups(page, 6)
  await button("Continue").click()
  await page.getByRole("heading", { name: "What should curatebrr do?" }).waitFor({ state: "hidden" })

  for (const lab of labs) {
    const { kind, secret, call, token } = lab
    const name = names[kind]
    const row = page.locator(".connectionrow").filter({ has: button(`Test ${name} lab`) })
    lab.relay = await relay(kind)
    const { logins } = lab.relay
    const active = value => call("/System/Info", { token: value, raw: true }).then(status => status === 200)
    const onlyLastActive = async what => {
      const states = await Promise.all(logins.map(active))
      assert.deepEqual(states, states.map((_, index) => index === states.length - 1), what)
    }
    const login = async (username, password) => {
      await field(`${name} username`).fill(username)
      await field(`${name} password`).fill(password)
      await button("Next: select libraries").click()
    }
    // Removes a device the way the server's own dashboard does.
    const devices = async () => (await call("/Devices", { token })).Items
    const endDevice = async (device, value) => {
      assert.ok(await active(value), `${device} still works before it is removed`)
      const found = (await devices()).filter(item => item.Name === device)
      assert.equal(found.length, 1, `${device} is listed once`)
      await call(`/Devices?id=${encodeURIComponent(found[0].Id)}`, { method: "DELETE", token })
      assert.equal(await active(value), false, `removing ${device} ends the login`)
    }
    const warned = scope => scope.getByRole("alert").filter({ hasText: `${name} did not confirm that curatebrr signed out` })
    const named = async scope => [...(await warned(scope).innerText()).matchAll(/remove “(curatebrr [A-Z2-7]{6})”/g)].map(match => match[1])
    lab.endDevice = endDevice
    lab.warned = warned
    lab.named = named
    const save = async () => {
      await button("Save connection").click()
      await dialog.waitFor({ state: "hidden" })
    }

    await navigate("Connections")
    await button("Add connection").click()
    await field("Kind").selectOption(kind)
    await field("Name").fill(`${name} lab`)
    await field("URL").fill(lab.relay.url)
    assert.equal(await dialog.getByLabel(/token|credential/i).count(), 0)
    await shoot(`${kind}-sign-in`, "Access and playback scope shown before connecting", dialog)
    await login("Mara", secret + "x")
    await dialog.getByRole("alert").filter({ hasText: `${name} refused that username or password.` }).waitFor()
    await shoot(`${kind}-refused`, "A wrong password explains itself", dialog)
    assert.equal(logins.length, 0)

    lab.relay.state.refuseSignOut = true
    await login("keeper", secret)
    await dialog.getByText("Playback covers every profile, only in selected libraries.").waitFor()
    await shoot(`${kind}-check-still-active`, "A check whose sign-out failed names the device to remove", dialog)
    await button("Cancel").click()
    await shoot(`${kind}-cancel-still-active`, "Canceling keeps the warning on the page", warned(page))
    const [abandoned, ...others] = await named(page)
    assert.deepEqual(others, [])
    await endDevice(abandoned, logins.at(-1))
    await button("Dismiss").click()
    assert.equal(await warned(page).count(), 0)
    lab.relay.state.refuseSignOut = false

    await button("Add connection").click()
    await field("Kind").selectOption(kind)
    await field("Name").fill(`${name} lab`)
    await field("URL").fill(lab.relay.url)
    await login("Mara", secret)
    await dialog.getByText("Playback covers only Mara.", { exact: false }).waitFor()
    assert.equal(await warned(page).count(), 0)
    await dialog.getByRole("checkbox", { name: /Movies/ }).check()
    await shoot(`${kind}-one-profile`, "An ordinary profile covers only its own playback", dialog)
    await save()
    await row.getByText("Playback covers only Mara.", { exact: false }).waitFor()
    await onlyLastActive("the check signs out and the saved login works")

    await button(`Edit ${name} lab`).click()
    await login("keeper", secret)
    await dialog.getByText("Playback covers every profile, only in selected libraries.").waitFor()
    await dialog.getByText("Signed in as keeper, a server administrator.", { exact: false }).waitFor()
    assert.ok(await dialog.getByRole("checkbox", { name: /Movies/ }).isChecked())
    assert.equal(await dialog.getByRole("checkbox", { name: /Private/ }).isChecked(), false)
    await shoot(`${kind}-every-profile`, "Administrator access and selected-library scope are both stated", dialog)
    await save()
    await row.getByText("Playback covers every profile", { exact: false }).waitFor()
    await onlyLastActive("replacing a login ends the previous one")

    lab.relay.state.refuseSignOut = true
    const replacedLogin = logins.at(-1)
    await button(`Edit ${name} lab`).click()
    await login("keeper", secret)
    await warned(dialog).waitFor()
    await save()
    await warned(page).waitFor()
    await shoot(`${kind}-replace-still-active`, "Both the check and the replaced login are named", page.locator("body"))
    const [checkDevice, replacedDevice, ...extra] = await named(page)
    assert.deepEqual(extra, [])
    await endDevice(checkDevice, logins.at(-2))
    await endDevice(replacedDevice, replacedLogin)
    await button("Dismiss").click()
    lab.relay.state.refuseSignOut = false
    await onlyLastActive("only the saved login is left")

    await button(`Edit ${name} lab`).click()
    await button("Next: select libraries").click()
    await dialog.getByText("Playback covers every profile, only in selected libraries.").waitFor()
    await save()
    await onlyLastActive("saving without a new login keeps the current one")
    await shoot(`${kind}-saved`, "Saved row states access and playback scope", row)
    lab.token = token
  }

  const player = async (lab, username, device, title, at) => {
    const { call, secret } = lab
    const item = lab.items.find(row => row.Name.startsWith(title))
    assert.ok(item, `${lab.kind} has ${lab.items.map(row => row.Name)}`)
    const session = await lab.signIn(username, device, secret)
    const token = session.AccessToken
    const body = { ItemId: item.Id, MediaSourceId: item.Id, PlaySessionId: device, PlayMethod: "DirectPlay", CanSeek: true, IsPaused: false, PositionTicks: at * SECONDS }
    await call("/Sessions/Playing", { token, device, body })
    return {
      pause: () => call("/Sessions/Playing/Progress", { token, device, body: { ...body, IsPaused: true, EventName: "pause" } }),
      stop: () => call("/Sessions/Playing/Stopped", { token, device, body }),
    }
  }
  const viewers = [["Mara", "tv", "Night Train", 285], ["Soren", "phone", "Paper Moons", 120], ["keeper", "tablet", "River Song", 60], ["Soren", "bedroom", "Family Tape", 285]]
  const plays = []
  for (const lab of labs)
    for (const [username, device, title, at] of viewers) plays.push(await player(lab, username, `${lab.kind}-${device}`, title, at))
  for (const play of plays) await play.pause()

  const visible = viewers.slice(0, 3)
  const expected = labs.flatMap(({ kind }) => visible.map(([viewer, , title, at]) => `${kind} ${viewer} ${title} ${at}`)).sort()
  let streams = []
  const seen = () => streams.map(row => `${row.serverKind} ${row.viewerName} ${plain(row.title)} ${row.positionSeconds}`).sort()
  await until(async () => {
    streams = (await api("GET", "/api/streams")).json.items
    return JSON.stringify(seen()) === JSON.stringify(expected)
  }, "six streams with their own viewers", 20_000).catch(error => { throw new Error(`${error.message}: ${JSON.stringify(seen())}`) })
  await navigate("Playing")
  await page.locator("article.stream-card").nth(5).waitFor()
  assert.equal(await page.getByText("Family Tape").count(), 0)
  await shoot("playing", "Three viewers on each server, none from the unselected library")

  for (const play of plays) await play.stop()
  await until(async () => (await api("GET", "/api/streams")).json.items.length === 0, "all players stopped", 20_000)
  for (const { kind } of labs) {
    const rows = (await api("GET", "/api/plays?short=show&server=" + kind)).json.items
    assert.deepEqual(rows.map(row => `${row.viewerName} ${plain(row.title)}${row.completed ? " completed" : ""}`).sort(),
      ["Mara Night Train completed", "Soren Paper Moons", "keeper River Song"])
  }
  await page.reload()
  await page.getByRole("button", { name: /^Open play of Night Train/ }).first().waitFor()
  assert.equal(await page.getByText("Family Tape").count(), 0)
  await shoot("history", "Each play belongs to its own viewer and only 90% counts as completed")
  await navigate("Play stats")
  await page.getByRole("link", { name: "Mara (Emby)", exact: true }).waitFor()
  await shoot("stats", "Viewers and selected libraries from both servers")
  const stats = (await api("GET", "/api/stats/watch?split=server")).json
  assert.ok(stats.plays >= 3)
  assert.deepEqual([...new Set(stats.leaderboards.libraries.map(row => row.name))], ["Movies"])

  for (const lab of labs) {
    const { kind, call, secret, relay: { logins } } = lab
    const name = names[kind]
    const stored = async () => (await api("GET", "/api/connections")).json.find(row => row.kind === kind)
    const connection = await stored()
    // Supplied through the API: a restricted profile's own token, which curatebrr must never end.
    const admin = await call(`/Users`, { token: lab.token })
    const mara = admin.find(user => user.Name === "Mara")
    const movies = lab.folders.find(folder => folder.Name === "Movies")
    await call(`/Users/${mara.Id}/Policy`, { token: lab.token, body: { ...mara.Policy, EnableAllFolders: false, EnabledFolders: [movies.id] } })
    const external = (await lab.signIn("Mara", "automation", secret)).AccessToken
    const works = value => call("/System/Info", { token: value, raw: true })
    const replaced = logins.at(-1)
    const { id, url, selectedLibraries } = connection
    const changed = await api("PUT", "/api/connections/" + id,
      { kind, name: `${name} lab`, url, selectedLibraries, credential: (kind === "emby" ? mara.Id + ":" : "") + external })
    assert.equal(changed.status, 200, changed.text)
    assert.equal(await works(replaced), 401, "the created login ends when a supplied credential replaces it")

    await until(async () => (await stored()).account?.name === "Mara", "the supplied profile is identified", 10_000)
    await navigate("Connections")
    await page.reload()
    const row = page.locator(".connectionrow").filter({ has: button(`Test ${name} lab`) })
    await button(`Test ${name} lab`).click()
    await row.getByText("Playback covers only Mara.", { exact: false }).waitFor()
    await button(`Edit ${name} lab`).click()
    await field(`${name} username`).fill("keeper")
    await field(`${name} password`).fill(secret)
    await button("Next: select libraries").click()
    await dialog.getByText("Playback covers every profile", { exact: false }).waitFor()
    await button("Save connection").click()
    await page.getByText(`The previous ${name} login or key still works.`, { exact: false }).waitFor()
    await shoot(`${kind}-external-kept`, "A supplied credential stays active and the owner is told")
    assert.equal(await works(external), 200, "a supplied credential survives replacement")

    const last = logins.at(-1)
    assert.equal(await works(last), 200)
    await button("Dismiss").click()
    await button(`Remove ${name} lab`).click()
    await shoot(`${kind}-remove`, "Removal says what happens to the login", dialog)
    await dialog.getByRole("button", { name: /^Remove/ }).last().click()
    await row.waitFor({ state: "hidden" })
    assert.equal(await lab.warned(page).count(), 0)
    assert.equal(await works(last), 401, "removal ends the created login")
    const history = async () => (await api("GET", "/api/plays?short=show&server=" + kind)).json?.items?.length ?? 0
    assert.equal(await history(), 0)
    const again = await api("POST", "/api/connections",
      { kind, name: `${name} lab`, url, selectedLibraries, uses: { playback: true }, login: { username: "keeper", password: secret } })
    assert.equal(again.status, 201, again.text)
    await until(async () => (await history()) === 3, "recorded plays return with the server", 10_000)
    lab.relay.state.refuseSignOut = true
    await page.reload()
    await button(`Remove ${name} lab`).click()
    await dialog.getByRole("button", { name: /^Remove/ }).last().click()
    await row.waitFor({ state: "hidden" })
    await shoot(`${kind}-remove-still-active`, "A removed connection still names its login", lab.warned(page))
    await lab.endDevice((await lab.named(page))[0], logins.at(-1))
    lab.relay.state.refuseSignOut = false
    const writes = [...new Set(lab.relay.calls.filter(row => row.method !== "GET").map(row => row.path.split("/").slice(-2).join("/")))]
    assert.deepEqual(writes.sort(), ["Sessions/Logout", "Users/AuthenticateByName"])
  }

  const { scratch } = JSON.parse(readFileSync(new URL("../../../../.evidence/verify/instance.json", import.meta.url), "utf8"))
  const secrets = labs.flatMap(lab => [lab.secret, ...lab.relay.logins])
  for (const entry of readdirSync(scratch, { recursive: true, withFileTypes: true })) {
    if (!entry.isFile()) continue
    const data = readFileSync(`${entry.parentPath}/${entry.name}`)
    assert.ok(secrets.every(secret => !data.includes(secret)), `${entry.name} holds a password or login`)
  }
  for (const lab of labs) lab.relay.close()
}
