// SPDX-License-Identifier: GPL-2.0-or-later

import { chooseSignInOnly } from "./settings.mjs"
import { randomUUID } from "node:crypto"
import { createServer } from "node:http"
import { once } from "node:events"

// Run on a fresh --empty instance. All upstream requests stay on loopback.
export default async function ({ page, appURL, api, capture, assert }) {
  await chooseSignInOnly(page)
  const observer = "a".repeat(32)
  const ServerId = "b".repeat(32)
  const Id = "c".repeat(32)
  const active = new Set()
  let logouts = 0
  const server = createServer((request, response) => {
    const address = new URL(request.url, "http://localhost")
    const path = address.pathname.split("/").slice(2).join("/")
    const header = request.headers.authorization ?? request.headers["x-emby-authorization"] ?? ""
    const DeviceId = /DeviceId="([^"]+)"/.exec(header)?.[1]
    const User = { Id, ServerId, Name: "Alex", HasPassword: true, HasConfiguredPassword: true, Policy: { IsDisabled: false } }
    const SessionInfo = { Id: "session", DeviceId, ServerId, UserId: Id }
    const reply = value => response.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify(value))
    request.resume()
    switch (path) {
      case "System/Info":
      case "System/Info/Public":
        return reply({ Id: ServerId, ProductName: "Jellyfin Server", Version: "12.4.0" })
      case "Users/" + observer:
        return reply({ Id: observer, ServerId, Policy: { IsAdministrator: false, EnableAllFolders: false, EnabledFolders: [] } })
      case "UserViews":
      case "Users/" + observer + "/Views":
        return reply({ Items: [] })
      case "QuickConnect/Initiate":
        return reply({ DeviceId, Code: "123456", Secret: randomUUID() })
      case "Users/AuthenticateWithQuickConnect":
      case "Users/AuthenticateByName":
        active.add(DeviceId)
        return reply({ ServerId, User, SessionInfo, AccessToken: randomUUID() })
      case "Users/Me":
      case "Users/" + Id:
        return reply(User)
      case "Sessions":
        return reply([SessionInfo])
      case "Sessions/Logout":
        if (active.delete(DeviceId)) logouts++
        return response.writeHead(204).end()
      default:
        return response.writeHead(404).end()
    }
  })
  server.listen(0, "127.0.0.1")
  await once(server, "listening")
  const button = name => page.getByRole("button", { name, exact: true })
  const heading = name => page.getByRole("heading", { name, exact: true })
  const both = async (label, expected) => {
    for (const width of [390, 1440]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
      await capture(label + "-" + width, expected)
    }
    await page.setViewportSize({ width: 390, height: 844 })
  }
  const provider = async (kind, name, label) => {
    const url = "http://127.0.0.1:" + server.address().port + "/" + kind
    const credential = (kind === "emby" ? observer + ":" : "") + randomUUID()
    const saved = await api("POST", "/api/connections", { kind, name, url, credential, selectedLibraries: [], uses: {} })
    assert.equal(saved.status, 201)
    await page.goto(appURL + "/connections")
    await button("Sign-in settings for " + name).click()
    await page.getByLabel("Public sign-in label", { exact: true }).fill(label)
    await page.getByLabel("Allow unencrypted HTTP", { exact: true }).check()
    if (kind === "emby") await both("settings", "Owner sees visibility, risk and explicit choice before enabling HTTP")
    await button("Enable sign-in").click()
    await page.getByRole("dialog").waitFor({ state: "hidden" })
  }
  const guest = { username: "alex", password: randomUUID() }
  const profile = async (name, link) => {
    await button(link ? "Link " + name : "Sign in with " + name).click()
    const proceed = button("Continue over HTTP")
    await proceed.waitFor()
    if (name === "Emby") {
      assert.equal(await page.getByLabel("Emby password").count(), 0)
      if (link) await both("http", "HTTP warning precedes credential entry")
    }
    await proceed.click()
    if (name === "Emby") {
      await page.getByLabel("Emby username").fill("Alex")
      await page.getByLabel("Emby password").fill(randomUUID())
      await page.getByRole("dialog").getByRole("button", { name: link ? "Link Emby" : "Sign in", exact: true }).click()
    }
    if (link) await page.getByRole("button", { name: new RegExp("^Unlink " + name) }).waitFor()
    else await button("Account").first().waitFor()
  }
  try {
    await provider("jellyfin", "Private cinema", "Family")
    await provider("emby", "Private TV", "Cinéma " + "映画の週末".repeat(22))
    assert.equal((await api("POST", "/api/auth/requesters", { ...guest, enabled: true, movies: true })).status, 201)
    await page.goto(appURL + "/account")
    await button("Link Jellyfin").waitFor()
    await both("owner", "Owner Account separates local and provider controls")
    await button("Sign out").last().click()
    await button("Sign in with Emby").waitFor()
    await both("login", "All three branded choices and local form, with no remote images")
    assert.equal(await button("Sign in with Silo").count(), 0)
    assert.equal(await page.evaluate(() => [...document.images].some(i => !i.naturalWidth || (i.src.startsWith("http") && new URL(i.src).origin !== location.origin))), false)
    await page.getByLabel("Username", { exact: true }).fill(guest.username)
    await page.getByLabel("Password", { exact: true }).fill(guest.password)
    await button("Sign in").click()
    await button("Account").click()
    await profile("Jellyfin", true)
    await profile("Emby", true)
    await both("requester", "Only the current requester's profiles appear with separate unlink actions")
    const links = (await api("GET", "/auth/profiles")).json
    assert.equal(links.items.length, 2)
    assert.doesNotMatch(JSON.stringify(links), /Private|127\.0\.0\.1|serverId|nativeId/)
    for (const kind of ["Jellyfin", "Emby"]) {
      await page.keyboard.press("Escape")
      await button("Sign out").click()
      await profile(kind, false)
      assert.equal((await api("GET", "/auth/status")).json.requester.username, guest.username)
      assert.equal((await api("GET", "/api/auth/me")).status, 403)
      await button("Account").click()
      await page.getByRole("button", { name: new RegExp("^Unlink " + kind) }).click()
      await button("Unlink " + kind).click()
      await button("Link " + kind).waitFor()
    }
    assert.equal((await api("GET", "/auth/profiles")).json.items.length, 0)
    await page.keyboard.press("Escape")
    await button("Sign out").click()
    await button("Sign in with Jellyfin").click()
    await button("Continue over HTTP").click()
    const guidance = "Could not verify a linked profile. Sign in with your curatebrr password to check your links in Account."
    await page.getByRole("alert").filter({ hasText: guidance }).waitFor()
    assert.equal((await api("GET", "/api/auth/me")).status, 401)
    await both("unlinked", "An approved but unlinked profile gets local sign-in guidance, not an expired-code message")
    assert.equal(logouts, 5)
    assert.equal(active.size, 0)
  } finally {
    server.close()
    server.closeAllConnections()
  }
}
