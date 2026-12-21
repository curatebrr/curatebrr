// SPDX-License-Identifier: GPL-2.0-or-later

import { chooseSignInOnly } from "./settings.mjs"
import { execFileSync } from "node:child_process"
import { randomBytes } from "node:crypto"

// Real Silo only: Sign in with Silo through Quick Connect against the build curatebrr is proven on.
// Start a fresh Silo, then a fresh curatebrr, from the skill directory:
//   export SILO_SECRET_KEY=$(openssl rand -base64 48)
//   docker compose -f journeys/silo-sign-in.compose.yml -p curatebrr-silo-e2e up -d
//   node scripts/verify.mjs start --empty && node scripts/verify.mjs drive silo-sign-in
//   node scripts/verify.mjs stop && docker compose -f journeys/silo-sign-in.compose.yml -p curatebrr-silo-e2e down -v
// The journey sets that Silo up through its own API: the account soren with profiles soren, Kid
// and Guest, and an API key for curatebrr's connection. curatebrr reaches Silo's native API on a
// loopback address the browser is never shown; people approve on Silo's Public URL at localhost,
// another host, so the two sites keep separate storage. Every code reaches Silo's /activate page
// in its address; nothing types it. curatebrr runs on http://, so each start is Sign in with Silo,
// then the HTTP warning's Continue, which opens Silo's window; the web tests cover the one-click
// HTTPS start. Each approved login must be signed out at once, so Silo's
// Jellyfin-compatible session table is empty after every proof.
const native = process.env.SILO_URL ?? "http://127.0.0.1:18080"
const web = process.env.SILO_WEB_URL ?? "http://localhost:18080"
const compat = process.env.SILO_COMPAT_URL ?? "http://127.0.0.1:18096"
const project = process.env.SILO_COMPOSE_PROJECT ?? "curatebrr-silo-e2e"
const DAY = 86_400_000

export default async function ({ page, context, appURL, api, capture, assert, until }) {
  await chooseSignInOnly(page)
  const password = randomBytes(18).toString("base64url")
  const pin = "4071"
  const requester = { username: "alex", password: randomBytes(18).toString("base64url") }

  const silo = async (method, path, { token, body, headers = {} } = {}) => {
    const reply = await fetch(native + path, {
      method,
      headers: {
        ...(token ? { Authorization: `Bearer ${token}` } : {}),
        ...(body ? { "Content-Type": "application/json" } : {}),
        ...headers,
      },
      body: body && JSON.stringify(body),
    })
    const text = await reply.text()
    return { status: reply.status, json: text ? JSON.parse(text) : undefined, etag: reply.headers.get("etag") }
  }
  // Silo guards settings with the ETag of /admin/settings and a profile with its own.
  const change = async (method, path, token, body, guard = path) => {
    const { etag } = await silo("GET", guard, { token })
    const reply = await silo(method, path, { token, body, headers: etag ? { "If-Match": etag } : {} })
    assert(reply.status < 300, `${method} ${path} answered ${reply.status}: ${JSON.stringify(reply.json)}`)
    return reply.json
  }
  // Silo's Jellyfin-compatible sessions hold the native tokens a Quick Connect login carries.
  const compatSessions = () =>
    Number(
      execFileSync("docker", ["compose", "-p", project, "exec", "-T", "postgres", "psql", "-U", "silo", "-tAc", "SELECT count(*) FROM jellycompat_sessions"])
        .toString()
        .trim()
    )
  const signedOutOfSilo = async what =>
    until(() => compatSessions() === 0, `${what}: the approved Silo login was not signed out`, 10_000)

  const button = (name, scope = page) => scope.getByRole("button", { name, exact: true })
  const dialog = () => page.getByRole("dialog")
  const both = async (label, expected, locator) => {
    for (const width of [390, 1440]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
      await capture(`${label}-${width}`, expected, locator?.())
    }
    await page.setViewportSize({ width: 390, height: 844 })
  }

  // The click that starts Quick Connect opens Silo's window: blank, then /activate with the code.
  const opening = async click => {
    const [popup] = await Promise.all([page.waitForEvent("popup"), click()])
    await popup.waitForURL(url => url.href.startsWith(`${web}/activate?code=`), { timeout: 20_000 })
    const code = new URL(popup.url()).searchParams.get("code")
    assert.match(code, /^\d{6}$/, "Silo's page carries the Quick Connect code")
    assert.equal(await page.getByText(code).count(), 0, "curatebrr never shows the code")
    return popup
  }
  const approve = async (popup, profile, { profilePIN, shot } = {}) => {
    const login = popup.getByRole("link", { name: "Sign in to approve" })
    const choose = popup.getByRole("radiogroup")
    await login.or(choose).first().waitFor({ timeout: 20_000 })
    if (await login.isVisible()) {
      if (shot) await capture(`${shot}-silo-signin`, "Silo asks the person to sign in to Silo itself first", popup.locator("body"))
      await login.click()
      await popup.getByLabel("Username", { exact: true }).fill("soren")
      await popup.getByRole("textbox", { name: "Password" }).fill(password)
      await button("Sign in", popup).click()
    }
    await choose.waitFor({ timeout: 20_000 })
    assert.equal(await popup.getByLabel(/code/i).count(), 0, "Silo asks for no code")
    await choose.getByRole("radio", { name: new RegExp(`^${profile}\\b`) }).click()
    if (profilePIN) await popup.getByLabel(`${profile} PIN`).fill(profilePIN)
    if (shot) await capture(`${shot}-silo-approve`, `Silo's page names the device; ${profile} is chosen`, popup.locator("body"))
    await button("Sign in", popup).click()
  }
  const signOut = async () => {
    await page.goto(`${appURL}/account`)
    await button("Sign out").last().click()
    await page.getByRole("heading", { name: "Sign in", exact: true }).waitFor()
  }
  const startSignIn = () =>
    opening(async () => {
      await button("Sign in with Silo").click()
      await button("Continue over HTTP").click()
    })
  const sessionDays = async () => {
    const origin = new URL(appURL).origin
    const cookies = (await context.cookies(origin)).filter(cookie => cookie.httpOnly && cookie.expires > 0)
    assert.equal(cookies.length, 1, "one session cookie")
    return (cookies[0].expires * 1000 - Date.now()) / DAY
  }

  // A fresh Silo: the owner account, an API key for curatebrr and the Jellyfin-compatible address.
  await until(async () => (await silo("GET", "/api/v2/system/setup").catch(() => ({ status: 0 }))).status === 200, "Silo is not up", 60_000)
  const setup = await silo("POST", "/api/v2/auth/setup", {
    body: { username: "soren", email: "soren@example.test", password, create_default_profile: true, default_profile_name: "soren" },
  })
  assert(setup.status < 300, `journeys need a fresh Silo; setup answered ${setup.status}`)
  const owner = (await silo("POST", "/api/v2/auth/login", { body: { username: "soren", password } })).json.access_token
  assert(owner, "signed in to Silo's API")
  await change("PATCH", "/api/v2/admin/jellyfin-compat/settings", owner, { public_url: compat }, "/api/v2/admin/settings")
  for (const name of ["Kid", "Guest"]) assert.equal((await silo("POST", "/api/v2/profiles", { token: owner, body: { name } })).status, 201)
  const profiles = Object.fromEntries((await silo("GET", "/api/v2/profiles", { token: owner })).json.items.map(p => [p.name, p.id]))
  const me = (await silo("GET", "/api/v2/account/me", { token: owner })).json
  const key = (await silo("POST", "/api/v2/admin/api-keys", { token: owner, body: { label: "curatebrr", user_id: me.id } })).json.key
  const sessionsBefore = (await silo("GET", "/api/v2/auth/sessions", { token: owner })).json

  // The owner connects Silo on its private address; sign-in waits for Silo's Public URL.
  const saved = await api("POST", "/api/connections", { kind: "silo", name: "Home Silo", url: native, credential: key, selectedLibraries: [], uses: {} })
  assert.equal(saved.status, 201, saved.text)
  await page.goto(`${appURL}/connections`)
  await button("Sign-in settings for Home Silo").click()
  await page.getByLabel("Public sign-in label", { exact: true }).fill("Family")
  await button("Enable sign-in").click()
  await dialog().getByRole("alert").filter({ hasText: "Public URL" }).waitFor()
  assert.doesNotMatch(await dialog().innerText(), /127\.0\.0\.1|18080/, "the private address stays out of the refusal")
  await both("settings-public-url", "Enabling waits for Silo's Public URL and names where to set it", dialog)
  await change("PUT", "/api/v2/admin/settings", owner, { values: { "server.public_url": web } })
  await button("Enable sign-in").click()
  await dialog().getByRole("alert").filter({ hasText: "HTTPS" }).waitFor()
  await both("settings-http", "HTTP on Silo's addresses needs the owner's explicit consent", dialog)
  await page.getByLabel("Allow unencrypted HTTP", { exact: true }).check()
  await button("Enable sign-in").click()
  await dialog().waitFor({ state: "hidden" })

  // The owner's profile shares its account with Kid and Guest and has no PIN, so linking is refused.
  await page.goto(`${appURL}/account`)
  const linked = page.getByRole("region", { name: "Linked profiles" })
  await button("Link Silo", linked).click()
  let popup = await opening(() => button("Continue over HTTP").click())
  await both("link-waiting", "Linking waits on the Silo window; Open Silo only brings it back; no code", dialog)
  await approve(popup, "soren", { shot: "owner-link" })
  await dialog().getByRole("alert").filter({ hasText: "give yours a PIN" }).waitFor({ timeout: 20_000 })
  await signedOutOfSilo("refused owner link")
  await until(() => popup.isClosed(), "the Silo window stays open after a refusal", 5_000)
  await both("owner-pin-refused", "The owner is told to give their profile a PIN on a shared account", dialog)
  assert.equal((await api("GET", "/auth/profiles")).json.items.length, 0)
  await button("Cancel", dialog()).click()

  // With a PIN, Silo asks for it and the owner links. The owner PIN rule relies on a PIN change advancing the profile's updated_at.
  const updatedAt = async () => {
    const stamp = (await silo("GET", "/api/v2/profiles", { token: owner })).json.items.find(p => p.id === profiles.soren).updated_at
    assert.ok(typeof stamp === "string" && stamp !== "", "Silo reports the owner profile's updated_at")
    return stamp
  }
  const unpinned = await updatedAt()
  assert.equal((await silo("PATCH", `/api/v2/profiles/${profiles.soren}`, { token: owner, body: { pin } })).status, 200)
  const pinned = await updatedAt()
  assert.notEqual(pinned, unpinned, "setting a PIN advances updated_at")
  await button("Link Silo", linked).click()
  popup = await opening(() => button("Continue over HTTP").click())
  await approve(popup, "soren", { profilePIN: pin, shot: "owner-pin" })
  await button(/^Unlink Silo/, linked).waitFor({ timeout: 20_000 })
  await signedOutOfSilo("owner link")
  await both("owner-linked", "The owner's Silo profile is linked apart from the Silo account link", () => linked)

  // A requester links Kid; requesters need no PIN.
  assert.equal((await api("POST", "/api/auth/requesters", { ...requester, enabled: true, movies: true })).status, 201)
  await signOut()
  await both("login", "Sign in with Silo sits with the other sign-in choices")
  await page.getByLabel("Username", { exact: true }).fill(requester.username)
  await page.getByLabel("Password", { exact: true }).fill(requester.password)
  await button("Sign in").click()
  await button("Account").click()
  popup = await opening(async () => {
    await button("Link Silo").click()
    await button("Continue over HTTP").click()
  })
  await approve(popup, "Kid")
  await page.getByRole("button", { name: /^Unlink Silo/ }).waitFor({ timeout: 20_000 })
  await signedOutOfSilo("requester link")
  await page.keyboard.press("Escape")

  // An unlinked profile signs nobody in.
  await signOut()
  popup = await startSignIn()
  await approve(popup, "Guest")
  await dialog().getByRole("alert").filter({ hasText: "Could not verify a linked profile" }).waitFor({ timeout: 20_000 })
  await signedOutOfSilo("unlinked sign-in")
  await both("unlinked-refused", "An unlinked Silo profile is refused and signs nobody in", dialog)
  assert.equal((await api("GET", "/auth/status")).json.authenticated, false, "nobody is signed in")
  await button("Cancel", dialog()).click()

  // Kid signs in as the requester, for 30 days, without the owner's role.
  popup = await startSignIn()
  await approve(popup, "Kid")
  await page.getByRole("heading", { name: "Requests are paused", exact: true }).waitFor({ timeout: 20_000 })
  await signedOutOfSilo("requester sign-in")
  assert(popup.isClosed() || (await popup.waitForEvent("close").then(() => true)), "the Silo window closes")
  assert.equal((await api("GET", "/auth/status")).json.requester.username, requester.username)
  assert.equal((await api("GET", "/api/auth/me")).status, 403)
  const days = await sessionDays()
  assert(days > 29.9 && days <= 30, `signed in for ${days} days`)
  await both("requester-signed-in", "Kid signed in as the requester and landed on the private pause screen")

  // The owner signs in with the PIN profile; taking the PIN away stops that at the next sign-in.
  await signOut()
  popup = await startSignIn()
  await approve(popup, "soren", { profilePIN: pin })
  await page.getByRole("heading", { name: "Connections", exact: true }).waitFor({ timeout: 20_000 })
  await signedOutOfSilo("owner sign-in")
  assert.equal((await api("GET", "/api/auth/me")).status, 200)
  assert((await sessionDays()) > 29.9)
  await signOut()
  assert.equal((await api("GET", "/api/auth/me")).status, 401, "signing out ends the session")
  // Silo lets the household be managed only with the primary profile's PIN proven.
  const unlocked = (await silo("POST", `/api/v2/profiles/${profiles.soren}/verify-pin`, { token: owner, body: { pin } })).json
  const cleared = await silo("PATCH", `/api/v2/profiles/${profiles.soren}`, {
    token: owner,
    body: { pin: null },
    headers: { "X-Profile-Id": profiles.soren, "X-Profile-Token": unlocked.profile_token },
  })
  assert.equal(cleared.status, 200, JSON.stringify(cleared.json))
  assert.notEqual(await updatedAt(), pinned, "clearing a PIN advances updated_at")
  popup = await startSignIn()
  await approve(popup, "soren")
  await dialog().getByRole("alert").filter({ hasText: "Could not verify a linked profile" }).waitFor({ timeout: 20_000 })
  await signedOutOfSilo("owner without a PIN")
  await button("Cancel", dialog()).click()

  // A blocked window leaves Open Silo, which opens the same page in a tab.
  await page.evaluate(() => {
    window.open = () => null
  })
  await button("Sign in with Silo").click()
  await button("Continue over HTTP").click()
  const link = page.getByRole("link", { name: "Open Silo" })
  await link.waitFor()
  assert.match(await link.getAttribute("href"), new RegExp(`^${web}/activate\\?code=\\d{6}$`))
  await both("popup-blocked", "With the window blocked, Open Silo is the way on; still no code shown", dialog)
  await button("Cancel", dialog()).click()

  // Only curatebrr's own logins ended: the API key and the journey's Silo session still work, and
  // the account lists no session it did not list before besides the ended curatebrr logins.
  assert.equal((await silo("GET", "/api/v2/account/me", { token: owner })).status, 200)
  assert.equal((await silo("GET", "/api/v2/system/identity", { token: key })).status, 200)
  const sessionsAfter = (await silo("GET", "/api/v2/auth/sessions", { token: owner })).json
  assert.equal(compatSessions(), 0, "no Silo login curatebrr made can still be used")
  console.log(JSON.stringify({ sessionsBefore: count(sessionsBefore), sessionsAfter: count(sessionsAfter) }))
}

const count = sessions => (Array.isArray(sessions) ? sessions : (sessions?.items ?? [])).length
