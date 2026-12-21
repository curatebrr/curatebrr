// SPDX-License-Identifier: GPL-2.0-or-later

import assert from "node:assert/strict"
import { spawn } from "node:child_process"
import { mkdir, mkdtemp, readFile, rm } from "node:fs/promises"
import { tmpdir } from "node:os"
import path from "node:path"
import { pathToFileURL } from "node:url"

const { chromium } = await import(pathToFileURL(path.join(process.env.PLAYWRIGHT_MODULE, "index.mjs")).href)
const directory = await mkdtemp(path.join(tmpdir(), "curatebrr-auth-"))
const evidence = path.resolve(".evidence/auth")
await mkdir(evidence, { recursive: true })
const origin = "http://127.0.0.1:17477"
const username = "owner"
const password = "test-only-owner-password"
let server
let browser
let page

async function start(secureCookie = false) {
  server = spawn(process.env.CURATEBRR_BINARY, ["--config-dir", directory, "serve"], {
    env: {
      ...process.env,
      CURATEBRR__HOST: "127.0.0.1",
      CURATEBRR__PORT: "17477",
      CURATEBRR__SECURE_COOKIE: String(secureCookie),
    },
    stdio: ["ignore", "pipe", "pipe"],
  })
  let output = ""
  server.stdout.on("data", chunk => {
    output += chunk
  })
  server.stderr.on("data", chunk => {
    output += chunk
  })
  const ready = Date.now() + 30_000
  while (Date.now() < ready) {
    if (server.exitCode !== null) throw new Error(`Server exited: ${output}`)
    try {
      if ((await fetch(`${origin}/health`)).ok) return
    } catch {
      /* Wait for the isolated server's listener. */
    }
    await new Promise(resolve => setTimeout(resolve, 100))
  }
  throw new Error("Isolated test server did not become ready")
}

async function stop() {
  if (!server || server.exitCode !== null) return
  await new Promise(resolve => {
    server.once("exit", resolve)
    server.kill("SIGTERM")
  })
}

async function screenshot(page, name) {
  await page.screenshot({
    path: path.join(evidence, `${name}.png`),
    fullPage: true,
    mask: [page.getByRole("textbox", { name: "API key", exact: true })],
  })
}

// Let the old page finish loading after another tab signs out, before its replacement arrives.
async function holdHome(context, chunk, errors) {
  const tab = await context.newPage()
  tab.on("pageerror", error => errors.push(error.message))
  const reads = []
  let released = false
  const held = tab.waitForRequest(`**/assets/${chunk}-*.js`)
  const release = Promise.withResolvers()
  await tab.route(`**/assets/${chunk}-*.js`, async route => {
    await release.promise
    await route.continue()
  })
  const status = tab.waitForResponse(response => new URL(response.url()).pathname === "/auth/status")
  await tab.goto(origin, { waitUntil: "commit" })
  assert.ok((await status).ok())
  await held
  await tab.route(
    `${origin}/`,
    async route => {
      tab.on("request", request => {
        const path = new URL(request.url()).pathname
        if (path.startsWith("/api/")) reads.push(path)
      })
      released = true
      release.resolve()
      await new Promise(resolve => setTimeout(resolve, 1000))
      await route.continue()
    },
    { times: 1 }
  )
  return async () => {
    await tab.waitForURL(url => url.origin === origin && url.pathname === "/sign-in")
    await tab.getByLabel("Password", { exact: true }).waitFor()
    assert.ok(released, `Released ${chunk} during the session reset`)
    assert.deepEqual(reads, [], `No owner reads after sign-out with delayed ${chunk}`)
    await tab.close()
  }
}

try {
  await start()
  browser = await chromium.launch({ headless: true })
  const context = await browser.newContext({ viewport: { width: 1280, height: 900 }, colorScheme: "dark" })
  page = await context.newPage()
  const errors = []
  page.on("pageerror", error => errors.push(error.message))
  await page.goto(origin)
  await page.waitForURL("**/setup")
  await page.getByRole("heading", { name: "Create owner account" }).waitFor()
  await screenshot(page, "01-setup-desktop")
  await page.setViewportSize({ width: 390, height: 844 })
  await screenshot(page, "02-setup-mobile")
  await page.getByLabel("Username", { exact: true }).fill(username)
  await page.getByLabel("Password", { exact: true }).fill(password)
  if (await page.getByLabel("Confirm password", { exact: true }).count()) {
    await page.getByLabel("Confirm password", { exact: true }).fill("does-not-match")
    await page.getByRole("button", { name: "Create owner account", exact: true }).click()
    await page.getByRole("alert").waitFor()
    await screenshot(page, "02b-setup-validation")
    await page.getByLabel("Confirm password", { exact: true }).fill(password)
  }
  await page.getByRole("button", { name: "Create owner account", exact: true }).click()
  const chooser = page.getByRole("heading", { name: "What should curatebrr do?" })
  await chooser.waitFor()
  await screenshot(page, "02c-chooser")
  assert.ok(await page.getByRole("checkbox", { name: "Refreshes" }).isChecked())
  await page.getByRole("button", { name: "Continue" }).click()
  await page.waitForURL(`${origin}/connections`)
  await page.getByRole("heading", { name: "Connections", exact: true }).waitFor()
  await page.getByRole("button", { name: /^More/ }).click()
  await page.locator(".sidebarfoot").getByRole("button", { name: "Sign out", exact: true }).waitFor()
  await screenshot(page, "03-signed-in-mobile")
  await page.getByRole("button", { name: "Close menu", exact: true }).click()
  await page.setViewportSize({ width: 1280, height: 900 })
  await screenshot(page, "04-signed-in-desktop")

  // The session must outlive both a page reload and a server restart.
  await page.reload()
  await page.locator(".sidebarfoot").getByRole("button", { name: "Sign out", exact: true }).waitFor()
  await stop()
  await start()
  await page.reload()
  await page.locator(".sidebarfoot").getByRole("button", { name: "Sign out", exact: true }).waitFor()
  const cookies = await context.cookies()
  const session = cookies.find(cookie => cookie.httpOnly)
  assert.ok(session, "A session cookie must be HttpOnly")
  assert.equal(session.sameSite, "Lax")

  await page.goto(`${origin}/account`)
  let generated = page.waitForResponse(
    response => response.url().endsWith("/api/auth/api-key") && response.request().method() === "POST"
  )
  await page.getByRole("button", { name: "Generate API key", exact: true }).click()
  const key = page.getByRole("textbox", { name: "API key", exact: true })
  const firstKey = (await (await generated).json()).key
  await page.getByText("API key set.", { exact: true }).waitFor()
  assert.equal(await key.count(), 0)
  assert.equal((await page.content()).includes(firstKey), false)
  assert.ok(firstKey.length > 20)
  assert.equal((await fetch(`${origin}/api/auth/me`, { headers: { "X-API-Key": firstKey } })).status, 200)
  await screenshot(page, "05-api-key-masked")
  await page.getByRole("button", { name: "Copy API key", exact: true }).waitFor()
  await page.getByRole("button", { name: "Close panel", exact: true }).click()
  let rotations = 0
  page.on("request", request => {
    if (request.url().endsWith("/api/auth/api-key") && request.method() === "POST") rotations++
  })
  await page.reload()
  await page.getByText("API key set.", { exact: true }).waitFor()
  await screenshot(page, "05d-key-before-owner-refetch")
  let releaseOwner
  const ownerGate = new Promise(resolve => {
    releaseOwner = resolve
  })
  await page.route("**/api/auth/me", async route => {
    await ownerGate
    await route.continue()
  })
  const ownerRequest = page.waitForRequest(request => request.url().endsWith("/api/auth/me"))
  const ownerResponse = page.waitForResponse(response => response.url().endsWith("/api/auth/me"))
  await page.evaluate(() => window.dispatchEvent(new Event("visibilitychange")))
  await ownerRequest
  await screenshot(page, "05e-key-during-owner-refetch-desktop")
  assert.equal(await page.getByText("•••• · Set", { exact: true }).count(), 1)
  assert.equal(await page.getByText("API key set.", { exact: true }).count(), 1)
  assert.equal(await page.getByText("Write-only", { exact: true }).count(), 0)
  await page.setViewportSize({ width: 390, height: 844 })
  await screenshot(page, "05f-key-during-owner-refetch-mobile")
  releaseOwner()
  assert.equal((await ownerResponse).status(), 200)
  await page.unroute("**/api/auth/me")
  await page.getByText("API key set.", { exact: true }).waitFor()
  await screenshot(page, "05g-key-after-owner-refetch")
  await page.setViewportSize({ width: 1280, height: 900 })
  await page.getByRole("button", { name: "Rotate API key", exact: true }).click()
  await page.getByRole("dialog", { name: "Rotate API key?", exact: true }).waitFor()
  await screenshot(page, "05b-rotation-after-reload-desktop")
  await page.setViewportSize({ width: 390, height: 844 })
  await screenshot(page, "05c-rotation-after-reload-mobile")
  assert.equal(rotations, 0, "Reloading and opening rotation must not replace the key")
  assert.equal((await fetch(`${origin}/api/auth/me`, { headers: { "X-API-Key": firstKey } })).status, 200)
  await page.getByRole("dialog").getByRole("button", { name: "Cancel", exact: true }).click()
  assert.equal(rotations, 0, "Cancel must keep the existing key")
  await page.setViewportSize({ width: 1280, height: 900 })
  await page.getByRole("button", { name: "Rotate API key", exact: true }).click()
  generated = page.waitForResponse(
    response => response.url().endsWith("/api/auth/api-key") && response.request().method() === "POST"
  )
  await page.getByRole("dialog").getByRole("button", { name: "Rotate API key", exact: true }).click()
  const nextKey = (await (await generated).json()).key
  assert.equal(rotations, 1, "Only confirmed rotation replaces the key")
  await page.getByRole("button", { name: "Copy API key", exact: true }).waitFor()
  assert.equal((await page.content()).includes(nextKey), false)
  await page.getByRole("button", { name: "Close panel", exact: true }).click()
  assert.notEqual(nextKey, firstKey)
  assert.equal((await fetch(`${origin}/api/auth/me`, { headers: { "X-API-Key": firstKey } })).status, 401)
  assert.equal((await fetch(`${origin}/api/auth/me`, { headers: { "X-API-Key": nextKey } })).status, 200)
  assert.equal((await fetch(`${origin}/api/auth/me`, { headers: { "X-API-Key": "invalid" } })).status, 401)
  await page.reload()
  await page.locator(".account").getByRole("button", { name: "Sign out", exact: true }).waitFor()
  assert.equal(await page.getByRole("textbox", { name: "API key", exact: true }).count(), 0)
  const suspended = await Promise.all(["router", "client"].map(chunk => holdHome(context, chunk, errors)))
  await page.locator(".account").getByRole("button", { name: "Sign out", exact: true }).click()
  await page.waitForURL(url => url.origin === origin && url.pathname === "/sign-in")
  await Promise.all(suspended.map(check => check()))
  assert.equal((await context.request.get(`${origin}/api/auth/me`)).status(), 401)
  await screenshot(page, "06-sign-in-desktop")
  await page.getByLabel("Username", { exact: true }).fill(username)
  await page.getByLabel("Password", { exact: true }).fill("wrong-password")
  await page.getByRole("button", { name: "Sign in", exact: true }).click()
  await page.getByRole("alert").waitFor()
  await screenshot(page, "07-wrong-password")
  await page.getByLabel("Password", { exact: true }).fill(password)
  await page.getByRole("button", { name: "Sign in", exact: true }).click()
  await page.waitForURL(`${origin}/connections`)
  await page.getByRole("heading", { name: "Connections", exact: true }).waitFor()
  await page.locator(".sidebarfoot").getByRole("button", { name: "Sign out", exact: true }).waitFor()
  await page.goto(`${origin}/setup`)
  await page.waitForURL(`${origin}/connections`)
  await page.getByRole("heading", { name: "Connections", exact: true }).waitFor()
  const refused = await context.request.post(`${origin}/auth/setup`, { data: { username: "other", password } })
  assert.equal(refused.status(), 409)
  await context.clearCookies()
  await page.reload()
  await page.waitForURL(url => url.origin === origin && url.pathname === "/sign-in")
  await page.setViewportSize({ width: 390, height: 844 })
  await screenshot(page, "08-sign-in-mobile")
  await page.goto(`${origin}/setup`)
  await page.waitForURL(url => url.origin === origin && url.pathname === "/sign-in")
  assert.equal((await fetch(`${origin}/api/missing`)).status, 401)
  assert.equal((await fetch(`${origin}/health`)).status, 200)
  assert.deepEqual(errors, [], "No browser runtime errors")
  await stop()
  await start(true)
  const secureSignIn = await fetch(`${origin}/auth/sign-in`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ username, password }),
  })
  assert.equal(secureSignIn.status, 200)
  const secureCookie = secureSignIn.headers.get("set-cookie")
  assert.match(secureCookie, /; Secure(?:;|$)/i)
  assert.match(secureCookie, /; HttpOnly(?:;|$)/i)
  assert.match(secureCookie, /; SameSite=Lax(?:;|$)/i)
  // Inspect the database bytes without printing credential values.
  const database = await readFile(path.join(directory, "curatebrr.db"))
  assert.equal(database.includes(Buffer.from(password)), false)
  assert.equal(database.includes(Buffer.from(firstKey)), false)
  assert.equal(database.includes(Buffer.from(nextKey)), false)
  console.log(
    "PASS: setup and validation, responsive screens, persisted session across restart, sign-out, wrong-password rejection, sign-in, API-key accept/reject/rotation without rendering secrets, first-run refusal, expired-session redirect, route guards, Secure cookie configuration, and no browser errors"
  )
} catch (error) {
  if (page && !page.isClosed()) await screenshot(page, "failure")
  throw error
} finally {
  await browser?.close()
  await stop()
  await rm(directory, { recursive: true, force: true })
}
