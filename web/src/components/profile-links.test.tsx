import { ownerGroups } from "@/test/groups"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router"
import { act, configure, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterAll, afterEach, expect, test, vi } from "vitest"
import { createAppRouter } from "@/router"
import { publicProviders, type ProfileLink, type Provider } from "@/lib/profiles"

const page = vi.hoisted(() => ({ http: true }))
vi.mock("@/lib/profiles", async original => ({
  ...(await original<typeof import("@/lib/profiles")>()),
  browserHTTP: () => page.http,
}))

const base = vi.hoisted(() => {
  const element = document.createElement("base")
  element.href = "/apps/curate/"
  document.head.prepend(element)
  return element
})
afterAll(() => base.remove())
afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  page.http = true
})

const emby: Provider = { id: "first", label: "Home", kind: "emby", insecure: false }
const jellyfin: Provider = { id: "second", label: "Cabin", kind: "jellyfin", insecure: true }
const silo: Provider = { id: "third", label: "Living room", kind: "silo", insecure: false }
const approveUrl = "https://silo.example/activate?code=654321"
const existing: ProfileLink = { id: 42, label: "Home", kind: "emby", providers: [emby.id], name: "Alex" }
const empty = () => new Response(null, { status: 204 })

function visit(page: "sign-in" | "household" | "account", providers: Provider[], links: ProfileLink[] = []) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const state = {
    authenticated: page !== "sign-in",
    writes: [] as { path: string; body: unknown }[],
    paths: [] as string[],
    providers,
    links,
    pending: false,
    delayed: undefined as Promise<Response> | undefined,
    deny: false,
    forbid: false,
    startFails: false,
  }
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    state.paths.push(url)
    const path = url.slice("/apps/curate".length)
    if (path === "/api/household/screens")
      return Response.json({ paused: false, discover: true, downloads: true, movies: true, tv: false })
    if (path === "/auth/status")
      return Response.json({
        setupRequired: false,
        authenticated: state.authenticated,
        groups: state.authenticated && page === "account" ? ownerGroups() : undefined,
        requester:
          state.authenticated && page !== "account" ? { username: "alex", movies: true, tv: false } : undefined,
      })
    if (path === "/auth/profile-providers") return Response.json({ items: state.providers })
    if (path === "/auth/profiles") return Response.json({ items: state.links })
    if (path === "/api/auth/me") return Response.json({ username: "owner" })
    if (path === "/api/auth/accounts") return Response.json({ items: [] })
    if (path.startsWith("/api/")) return Response.json([])
    state.writes.push({ path, body: init.body ? JSON.parse(String(init.body)) : null })
    if (init.redirect !== "error") return Response.json({}, { status: 400 })
    if (path === "/auth/profiles/42" && init.method === "DELETE") {
      state.links = []
      return empty()
    }
    if (path.endsWith("/cancel")) return empty()
    if (state.delayed) return state.delayed
    if (state.deny) return Response.json({ error: "private upstream details" }, { status: 401 })
    if (path.endsWith("/jellyfin"))
      return Response.json(
        { attempt: "one-time", code: "123456", expiresAt: "2099-01-01T00:00:00Z", interval: 1 },
        { status: 201 }
      )
    if (path.endsWith("/silo") && state.startFails) return new Response(null, { status: 503 })
    if (path.endsWith("/silo"))
      return Response.json(
        { attempt: "one-time", code: "654321", expiresAt: "2099-01-01T00:00:00Z", interval: 1, approveUrl },
        { status: 201 }
      )
    if (state.forbid) return Response.json({ error: "Give your Silo profile a PIN first." }, { status: 403 })
    if (state.pending) {
      state.pending = false
      return Response.json({ pending: true }, { status: 202 })
    }
    if (path.startsWith("/auth/profiles/")) {
      state.links = [existing]
      return empty()
    }
    state.authenticated = true
    return Response.json({ username: "alex" })
  })
  const history = createMemoryHistory({ initialEntries: [`/apps/curate/${page}`] })
  const router = createAppRouter(history, client)
  const view = render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return { state, client, history, ...view }
}

async function click(name: string | RegExp) {
  fireEvent.click(await screen.findByRole("button", { name }))
}

function enterEmby() {
  fireEvent.change(screen.getByLabelText("Emby username"), { target: { value: "Alex" } })
  fireEvent.change(screen.getByLabelText("Emby password"), { target: { value: "fixture-only" } })
}

test("Emby sign-in prompts for a specific label and warns before credentials on an HTTP browser", async () => {
  const { state, client, history } = visit("sign-in", [emby, { ...emby, id: "third", label: "Studio" }])
  await click("Sign in with Emby")
  expect(screen.queryByLabelText("Emby password")).toBeNull()
  await click("Studio")
  expect(screen.getByRole("alert").textContent).toContain("unencrypted HTTP")
  expect(screen.queryByLabelText("Emby password")).toBeNull()
  expect(state.writes).toEqual([])
  await click("Continue over HTTP")
  enterEmby()
  const dialog = within(screen.getByRole("dialog"))
  state.deny = true
  fireEvent.click(dialog.getByRole("button", { name: "Sign in" }))
  expect((await dialog.findByRole("alert")).textContent).toContain("Could not verify")
  expect(document.body.textContent).not.toContain("private upstream")
  expect((screen.getByLabelText("Emby password") as HTMLInputElement).value).toBe("")
  expect(state.writes).toEqual([
    {
      path: "/auth/sign-in/emby",
      body: { provider: "third", username: "Alex", password: "fixture-only", browserHTTP: true },
    },
  ])
  expect(client.getMutationCache().getAll()).toHaveLength(0)
  expect(JSON.stringify(client.getQueriesData({}))).not.toContain("fixture-only")
  state.deny = false
  enterEmby()
  fireEvent.click(dialog.getByRole("button", { name: "Sign in" }))
  await screen.findByRole("heading", { name: "Discover" })
  expect(history.location.href).toBe("/apps/curate/household")
  expect(state.paths.every(url => url.startsWith("/apps/curate/"))).toBe(true)
})

test("changing the selected provider clears credentials and cannot switch installations", async () => {
  const { state, client } = visit("sign-in", [emby])
  await click("Sign in with Emby")
  await click("Continue over HTTP")
  enterEmby()
  state.providers = [{ ...emby, id: "replacement" }]
  await act(async () => {
    await client.invalidateQueries({ queryKey: publicProviders.queryKey })
  })
  expect((await screen.findByRole("alert")).textContent).toContain("changed")
  expect(screen.queryByLabelText("Emby password")).toBeNull()
  expect(state.writes).toEqual([])
})

test("Quick Connect waits for approval and posts only the attempt to each poll", async () => {
  const { state, client } = visit("sign-in", [jellyfin])
  state.pending = true
  await click("Sign in with Jellyfin")
  expect(state.writes).toEqual([])
  await click("Continue over HTTP")
  await screen.findByText("123456")
  expect(JSON.stringify(client.getQueriesData({}))).not.toMatch(/one-time|123456/)
  await screen.findByRole("heading", { name: "Discover" }, { timeout: 4000 })
  const poll = { path: "/auth/sign-in/jellyfin/poll", body: { attempt: "one-time" } }
  expect(state.writes).toEqual([
    { path: "/auth/sign-in/jellyfin", body: { provider: "second", browserHTTP: true } },
    poll,
    poll,
  ])
})

test.each(["household", "account"] as const)(
  "%s signs in to link, unlinks explicitly and cancels Quick Connect",
  async page => {
    const { state } = visit(page, [jellyfin, emby])
    if (page === "household") await click("Account")
    await click("Link Emby")
    await click("Continue over HTTP")
    enterEmby()
    fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Link Emby" }))
    await click(/Unlink Emby · Home · Alex/)
    expect(state.writes.map(r => r.path)).toEqual(["/auth/profiles/emby"])
    expect(screen.queryByRole("button", { name: "Link Emby" })).toBeNull()
    await click("Unlink Emby")
    await screen.findByRole("button", { name: "Link Emby" })
    await click("Link Jellyfin")
    await click("Continue over HTTP")
    await screen.findByText("123456")
    await click("Cancel")
    expect(state.writes.map(r => r.path)).toEqual([
      "/auth/profiles/emby",
      "/auth/profiles/42",
      "/auth/profiles/jellyfin",
      "/auth/profiles/cancel",
    ])
    if (page === "household")
      expect(
        state.paths.every(url => url.startsWith("/apps/curate/auth/") || url.startsWith("/apps/curate/api/household/"))
      ).toBe(true)
  }
)

test("a disabled sign-in still offers unlinking and never exposes the legacy owner actions to requesters", async () => {
  visit("household", [], [{ ...existing, providers: [] }])
  await click("Account")
  await screen.findByText("Sign-in unavailable")
  expect(screen.getByRole("button", { name: /Unlink Emby/ })).toBeTruthy()
  expect(document.body.textContent).not.toMatch(/Plex|Silo|API key|server|viewers/i)
})

test("a late successful poll after dismissal cannot finish sign-in", async () => {
  const { state, history } = visit("sign-in", [jellyfin])
  await click("Sign in with Jellyfin")
  await click("Continue over HTTP")
  await screen.findByText("123456")
  let release!: (value: Response) => void
  state.delayed = new Promise(resolve => {
    release = resolve
  })
  await vi.waitFor(() => expect(state.writes.at(-1)?.path).toBe("/auth/sign-in/jellyfin/poll"), { timeout: 2500 })
  await click("Cancel")
  expect(state.writes.at(-1)?.path).toBe("/auth/sign-in/cancel")
  const before = history.location.href
  const count = state.paths.length
  await act(async () => {
    release(Response.json({ username: "alex" }))
    await state.delayed
  })
  expect(history.location.href).toBe(before)
  expect(state.paths).toHaveLength(count)
  expect(screen.queryByText("123456")).toBeNull()
})

test("one linked installation blocks its aliases and leaves independent labels available", async () => {
  const providers = [emby, { ...emby, id: "alias", label: "Alias" }, { ...emby, id: "other", label: "Studio" }]
  const { state } = visit("household", providers, [{ ...existing, providers: ["first", "alias"] }])
  await click("Account")
  await click("Link Emby")
  await screen.findByText("Emby · Studio")
  expect(screen.queryByText("Alias")).toBeNull()
  expect(state.writes).toEqual([])
})

function stubWindow() {
  const opened = {
    closed: false,
    close: vi.fn(() => {
      opened.closed = true
    }),
    focus: vi.fn(),
    location: { replace: vi.fn() },
  }
  const open = vi.spyOn(window, "open").mockReturnValue(opened as unknown as Window)
  return { opened, open }
}

test("one click on Sign in with Silo opens Silo's approval page over HTTPS", async () => {
  page.http = false
  const { state, history } = visit("sign-in", [silo])
  const { opened, open } = stubWindow()
  await click("Sign in with Silo")
  expect(open).toHaveBeenCalledWith("about:blank", "_blank", "popup,width=520,height=720")
  await waitFor(() => expect(opened.location.replace).toHaveBeenCalledWith(approveUrl))
  expect(document.body.textContent).not.toContain("654321")
  await screen.findByRole("heading", { name: "Discover" }, { timeout: 4000 })
  expect(opened.close).toHaveBeenCalled()
  expect(history.location.href).toBe("/apps/curate/household")
  expect(open).toHaveBeenCalledTimes(1)
  expect(state.writes.map(r => r.path)).toEqual(["/auth/sign-in/silo", "/auth/sign-in/silo/poll"])
})

test("the Silo window survives React's StrictMode remount", async () => {
  configure({ reactStrictMode: true })
  try {
    page.http = false
    visit("sign-in", [silo])
    const { opened } = stubWindow()
    await click("Sign in with Silo")
    await waitFor(() => expect(opened.location.replace).toHaveBeenCalledWith(approveUrl))
  } finally {
    configure({ reactStrictMode: false })
  }
})

test("a Silo start that fails closes the window its click opened", async () => {
  page.http = false
  const { state } = visit("sign-in", [silo])
  state.startFails = true
  const { opened, open } = stubWindow()
  await click("Sign in with Silo")
  expect(open).toHaveBeenCalledWith("about:blank", "_blank", "popup,width=520,height=720")
  await screen.findByText("Profile verification is unavailable. Try again later.")
  expect(opened.close).toHaveBeenCalled()
  expect(opened.location.replace).not.toHaveBeenCalled()
})

test("over HTTP the warning's Continue opens Silo, and Open Silo only brings it back", async () => {
  const { state, history } = visit("sign-in", [silo])
  state.pending = true
  const { opened, open } = stubWindow()
  await click("Sign in with Silo")
  expect(open).not.toHaveBeenCalled()
  await click("Continue over HTTP")
  expect(open).toHaveBeenCalledWith("about:blank", "_blank", "popup,width=520,height=720")
  await waitFor(() => expect(opened.location.replace).toHaveBeenCalledWith(approveUrl))
  expect(screen.getByText(/Approve your profile in the Silo window/)).toBeTruthy()
  expect(document.body.textContent).not.toContain("654321")
  expect(fireEvent.click(screen.getByRole("link", { name: "Open Silo" }))).toBe(false)
  expect(open).toHaveBeenCalledTimes(1)
  expect(opened.focus).toHaveBeenCalled()
  await screen.findByRole("heading", { name: "Discover" }, { timeout: 4000 })
  expect(opened.close).toHaveBeenCalled()
  expect(history.location.href).toBe("/apps/curate/household")
  const poll = { path: "/auth/sign-in/silo/poll", body: { attempt: "one-time" } }
  expect(state.writes).toEqual([
    { path: "/auth/sign-in/silo", body: { provider: "third", browserHTTP: true } },
    poll,
    poll,
  ])
})

test("a blocked Silo window leaves the Open Silo link to open a new tab", async () => {
  visit("sign-in", [silo])
  const open = vi.spyOn(window, "open").mockReturnValue(null)
  await click("Sign in with Silo")
  await click("Continue over HTTP")
  const link = await screen.findByRole("link", { name: "Open Silo" })
  expect(link.getAttribute("href")).toBe(approveUrl)
  expect(link.getAttribute("target")).toBe("_blank")
  expect(link.getAttribute("rel")).toBe("noopener noreferrer")
  expect(fireEvent.click(link)).toBe(true)
  expect(open).toHaveBeenCalledTimes(2)
  expect(screen.getByRole("status").textContent).toBe("Waiting for approval…")
})

test("Account links a Silo profile for sign-in apart from the Silo account and shows the owner PIN rule", async () => {
  const { state } = visit("account", [silo])
  const accounts = within(await screen.findByRole("region", { name: "Linked accounts" }))
  expect(await accounts.findByRole("button", { name: "Link Silo" })).toBeTruthy()
  const profiles = within(screen.getByRole("region", { name: "Linked profiles" }))
  expect(await profiles.findByText(/Silo sign-in is separate from your Silo account/)).toBeTruthy()
  const { opened } = stubWindow()
  state.forbid = true
  fireEvent.click(await profiles.findByRole("button", { name: "Link Silo" }))
  await click("Continue over HTTP")
  await waitFor(() => expect(opened.location.replace).toHaveBeenCalledWith(approveUrl))
  const alert = await within(screen.getByRole("dialog")).findByRole("alert", {}, { timeout: 4000 })
  expect(alert.textContent).toBe("Give your Silo profile a PIN first.")
  expect(opened.close).toHaveBeenCalled()
  expect(state.writes.map(r => r.path)).toEqual([
    "/auth/profiles/silo",
    "/auth/profiles/silo/poll",
    "/auth/profiles/cancel",
  ])
})
