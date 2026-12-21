// SPDX-License-Identifier: GPL-2.0-or-later

// Run on `start --plex-tv`, then `fixture watching` and `fixture people`. The owner links their
// Plex account and two of their Silo profiles from Account by signing in to each, signs in with
// Plex, finds no Silo sign-in (the Silo account link never signs in), is refused with a Plex account nobody linked,
// then unlinks both. The stub
// stands in for plex.tv and Silo: a journey route is the person approving the code there.
// Users lists the linked person. Play stats count them once. Only the displayed names change.
export default async function ({ page, context, navigate, capture, api, upstream, assert }) {
  const OWNER = { username: "owner", password: "test-only-owner-password" }
  const approvePlex = () => upstream.route("GET /plextv/api/v2/pins/4242", 200, { id: 4242, code: "VERIFYPIN", authToken: "verify-user-token" })
  const approveSilo = () =>
    upstream.route("POST /silo/api/v2/auth/device/poll", 200, {
      status: "approved", poll_after: 0, opened: true, profile_id: "", profile_token: "", temporary: false,
      tokens: { access_token: "verify-paired-token", refresh_token: "verify-refresh", expires_in: 900, user: { id: "u-soren", username: "soren", email: "", role: "admin", permissions: [], download_allowed: true, password_change_required: false } },
    })
  // The Plex recorder may store new plays meanwhile; any other new play row fails the journey.
  let kept
  const plays = async () => {
    const items = (await api("GET", "/api/plays?limit=500&short=show")).json.items
    kept ??= new Set(items.map(item => item.id))
    const added = items.filter(item => !kept.has(item.id) && item.source !== "recorder")
    assert.deepEqual(added, [], "linking or unlinking added a play")
    return items.filter(item => kept.has(item.id))
  }
  const cleanups = path => upstream.requests().filter(request => request.path === path)
  const allAccepted = (requests, what) =>
    assert(requests.every(request => request.status === 204), `${what} carried a token other than the one the approval issued`)
  const viewerCount = async () => (await api("GET", "/api/stats/watch?period=30d")).json.viewers
  const section = () => page.getByRole("region", { name: "Linked accounts" })
  const row = kind => section().locator(".linkrow").filter({ has: page.locator(".linkkind", { hasText: new RegExp(`^${kind}$`) }) })
  const width = async w => page.setViewportSize({ width: w, height: w === 390 ? 844 : 900 })
  const signOut = async () => {
    await page.goto(new URL("/account", page.url()).href)
    await page.getByRole("button", { name: "Sign out", exact: true }).last().click()
    await page.getByRole("heading", { name: "Sign in", exact: true }).waitFor()
  }

  // Plex opens in a window of its own with the code in its address; nobody reads or types it.
  await context.route("https://app.plex.tv/**", route => route.fulfill({ status: 200, contentType: "text/html", body: "<title>Plex</title>Plex" }))
  const startPlex = async button => {
    const [popup] = await Promise.all([page.waitForEvent("popup"), button.click()])
    await popup.waitForURL(url => url.href.startsWith("https://app.plex.tv/auth#") && url.href.includes("code=VERIFYPIN"))
    await page.getByText("Waiting for Plex…").waitFor()
    assert.equal(await page.getByText("VERIFYPIN").count(), 0, "no Plex code on the page")
    return popup
  }

  const original = await plays()
  assert(original.length > 40, "the fixture holds the month of plays")
  const apart = await viewerCount()

  await navigate("Users")
  await page.getByRole("heading", { name: "No one has linked accounts yet" }).waitFor()
  await capture("viewers-empty-390", "Users before anyone links: the dashed empty block with Open Account")
  await width(1440)
  await capture("viewers-empty-1440", "Users empty at 1440")
  await width(390)

  // Link Plex.
  await navigate("Account")
  const linkPopup = await startPlex(row("Plex").getByRole("button", { name: "Link Plex" }))
  await capture("link-plex-pending-390", "Linking Plex: Plex opened in its own window; waiting, Show Plex, Cancel; no code", section())
  approvePlex()
  await row("Plex").getByText("on Friend's Plex, Plex Watch").waitFor()
  assert(linkPopup.isClosed() || (await linkPopup.waitForEvent("close")), "the Plex window closes once linked")
  upstream.clearRoutes()
  await capture("link-plex-done-390", "Plex linked as Soren on both servers the account can use", section())

  // Link Silo, choosing the owner's two profiles.
  await row("Silo").getByRole("button", { name: "Link Silo" }).click()
  await page.getByText("4821 7730").waitFor()
  assert((await page.getByRole("link", { name: "Open Silo" }).getAttribute("href")).endsWith("/silo/pair?code=48217730"), "Open Silo goes to Silo's own pairing page")
  await capture("link-silo-pending-390", "Linking Silo: the pairing code to approve in Silo", section())
  approveSilo()
  const choice = section().getByRole("group", { name: "Signed in to Silo as soren. Which profiles are yours?" })
  await choice.waitFor()
  upstream.clearRoutes()
  await choice.getByRole("button", { name: "Cancel" }).scrollIntoViewIfNeeded()
  await capture("link-silo-choose-390", "Silo approved: choose which of the account's profiles are yours", choice)
  await choice.getByRole("checkbox", { name: "Soren", exact: true }).check()
  await choice.getByRole("checkbox", { name: "SOREN", exact: true }).check()
  await choice.getByRole("button", { name: "Link profiles" }).click()
  await row("Silo").getByText("SOREN, Soren on Silo").waitFor()
  await capture("account-linked-390", "Account: Plex and Silo linked, each with its name and servers", section())
  await width(1440)
  await capture("account-linked-1440", "Account at 1440: Linked accounts beside the key and session cards")
  await width(390)

  const linked = (await api("GET", "/api/people/linked")).json.items
  assert.equal(linked.length, 1, "one linked person")
  const person = linked[0]
  console.log("linked person", JSON.stringify(person))
  const recorded = person.accounts.flatMap(account => account.viewers.filter(viewer => viewer.viewerId !== null).map(viewer => `${account.kind}:${viewer.serverName}:${viewer.name}`))
  assert.deepEqual(recorded.sort(), ["plex:Plex Watch:Soren", "silo:Silo: SOREN ", "silo:Silo:Soren"].sort(), "the recorded viewers the links cover")
  assert(!JSON.stringify(person).includes("verify-user-token") && !JSON.stringify(person).includes("verify-paired-token"), "no token in the answer")
  assert.equal(await viewerCount(), apart - 2, "Plex Soren and both Silo profiles count as one person")
  const covered = new Set(person.accounts.flatMap(account => account.viewers.map(viewer => viewer.viewerId)))
  const expected = original.map(play => covered.has(play.viewerId) ? { ...play, viewerName: OWNER.username } : play)
  assert.deepEqual(await plays(), expected, "only the display names of linked viewers change")
  const logouts = cleanups("/silo/api/v2/auth/logout")
  assert.equal(logouts.length, 1, "the paired Silo login session is revoked at once")
  allAccepted(logouts, "a Silo logout")
  const signouts = cleanups("/plextv/api/v2/users/signout")
  assert.equal(signouts.length, 1, "the approved Plex token is signed out at once")
  allAccepted(signouts, "a plex.tv sign-out")

  for (const w of [390, 1440]) {
    await width(w)
    await navigate("Users")
    const card = page.getByRole("region", { name: OWNER.username })
    await card.getByText("Also covers Friend's Plex; curatebrr has recorded no plays there.").waitFor()
    await capture(`viewers-linked-${w}`, `Users at ${w}: the owner with Plex (two servers, one with plays) and Silo (two profiles)`)
  }
  await width(390)

  // Sign in with Plex; Silo only links.
  await signOut()
  await page.getByText("Use your curatebrr password or a linked account.").waitFor()
  assert.equal(await page.getByRole("button", { name: "Sign in with Silo" }).count(), 0, "the sign-in page offers no Silo")
  assert.equal(await page.getByText("Silo").count(), 0, "the sign-in page never mentions Silo")
  assert.equal(await page.getByRole("button", { name: /Sign in with (Jellyfin|Emby)/ }).count(), 0, "unconfigured providers stay hidden")
  await capture("sign-in-options-390", "Sign in: password and Sign in with Plex only")
  await width(1440)
  await capture("sign-in-options-1440", "Sign in at 1440")
  await width(390)
  const signInPopup = await startPlex(page.getByRole("button", { name: "Sign in with Plex" }))
  await capture("sign-in-plex-pending-390", "Sign in with Plex: waiting for the Plex window, Show Plex, Cancel; no code")
  approvePlex()
  await page.getByRole("heading", { name: "Home", exact: true }).waitFor()
  assert(signInPopup.isClosed() || (await signInPopup.waitForEvent("close")), "the Plex window closes once signed in")
  upstream.clearRoutes()
  assert.equal((await api("GET", "/api/auth/me")).status, 200, "Plex signed the owner in")

  const siloStarts = cleanups("/silo/api/v2/auth/device/start").length
  assert.equal((await api("POST", "/auth/sign-in/silo")).status, 409, "a signed-in browser starts no Silo sign-in")
  assert.equal(cleanups("/silo/api/v2/auth/device/start").length, siloStarts, "the Silo account link never starts a sign-in")

  // A Plex account nobody linked signs nobody in.
  await signOut()
  upstream.route("GET /plextv/api/v2/user", 200, { id: 4242, uuid: "stranger", username: "stranger", title: "Stranger" })
  await startPlex(page.getByRole("button", { name: "Sign in with Plex" }))
  approvePlex()
  await page.getByRole("alert").getByText("This account is not linked to curatebrr.", { exact: false }).waitFor()
  upstream.clearRoutes()
  await capture("sign-in-refused-390", "An unlinked Plex account is refused with a plain message; still on Sign in")
  assert.equal((await api("GET", "/api/auth/me")).status, 401, "the refused sign-in created no session")
  await page.getByLabel("Username", { exact: true }).fill(OWNER.username)
  await page.getByLabel("Password", { exact: true }).fill(OWNER.password)
  await page.getByRole("button", { name: "Sign in", exact: true }).click()
  await page.getByRole("heading", { name: "Home", exact: true }).waitFor()

  // Unlink from the same place.
  await navigate("Account")
  await row("Plex").getByRole("button", { name: "Unlink Plex" }).click()
  await row("Plex").getByText("Not linked").waitFor()
  await capture("unlinked-plex-390", "Plex unlinked; Silo stays linked", section())
  assert.equal(await viewerCount(), apart - 1, "Plex Soren counts alone again")
  await row("Silo").getByRole("button", { name: "Unlink Silo" }).click()
  await row("Silo").getByText("Not linked").waitFor()
  assert.equal(await viewerCount(), apart, "unlinking restores every viewer")
  assert.deepEqual((await api("GET", "/api/people/linked")).json.items, [], "no linked person remains")
  assert.deepEqual(await plays(), original, "unlinking changed a play")
  await navigate("Users")
  await page.getByRole("heading", { name: "No one has linked accounts yet" }).waitFor()

  const allLogouts = cleanups("/silo/api/v2/auth/logout")
  const allSignouts = cleanups("/plextv/api/v2/users/signout")
  assert.equal(allSignouts.length, 3, "each approved Plex PIN, including the refused one, is signed out")
  allAccepted(allLogouts, "a Silo logout")
  allAccepted(allSignouts, "a plex.tv sign-out")
  const pinPolls = cleanups("/plextv/api/v2/pins/4242").length
  console.log("plex.tv PIN polls", pinPolls)
}
