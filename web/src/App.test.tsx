import { ownerGroups } from "@/test/groups"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router"
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { createAppRouter } from "@/router"
import { ownerOptions } from "@/lib/auth"
import type { LinkedAccount } from "@/lib/accounts"

afterEach(() => vi.unstubAllGlobals())

const plexAccount: LinkedAccount = {
  kind: "plex",
  name: "Soren",
  linkedAt: "2026-12-11T12:00:00Z",
  viewers: [
    { serverId: "friend", serverName: "Friend", name: "Soren", viewerId: null, serverRecorded: false },
    { serverId: "home", serverName: "Home", name: "Soren", viewerId: 2, serverRecorded: true },
  ],
}
const siloAccount: LinkedAccount = {
  kind: "silo",
  name: "soren",
  linkedAt: "2026-12-11T12:00:00Z",
  viewers: [{ serverId: "silo", serverName: "Silo", name: "Soren", viewerId: null, serverRecorded: true }],
}
const accountStart = (kind: string) => ({
  code: kind === "plex" ? "PLEXCODE" : "1234 5678",
  authUrl: kind === "plex" ? "https://app.plex.tv/auth#?code=PLEXCODE" : "http://silo.test/pair?code=12345678",
  expiresAt: "2099-01-01T00:00:00Z",
  ...(kind === "silo" ? { interval: 1 } : {}),
})

function serveAuth({
  owner = true,
  signedIn = false,
  apiKeySet = false,
  signOutStatus = 204,
  ownerStatus = 200,
  linkedStatus = 200,
} = {}) {
  let hasOwner = owner
  let authenticated = signedIn
  let nextKey = 0
  let accounts: LinkedAccount[] = []
  const requests: { path: string; body: unknown }[] = []
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input)
    requests.push({ path, body: init?.body ? JSON.parse(String(init.body)) : null })
    const json = (value: unknown, status = 200) =>
      new Response(JSON.stringify(value), {
        status,
        headers: { "Content-Type": "application/json" },
      })
    if (path === "/auth/profile-providers" || path === "/auth/profiles") return json({ items: [] })
    if (path === "/auth/status")
      return json({ setupRequired: !hasOwner, authenticated, groups: authenticated ? ownerGroups() : undefined })
    if (path === "/auth/setup") {
      if (hasOwner) return json({ error: "Owner already exists" }, 409)
      hasOwner = true
      authenticated = true
      return json({ username: "owner" }, 201)
    }
    if (path === "/auth/sign-in") {
      const credentials = JSON.parse(String(init?.body))
      if (credentials.password !== "correct password") return json({ error: "Invalid credentials" }, 401)
      authenticated = true
      return json({ username: "owner" })
    }
    const signIn = path.match(/^\/auth\/sign-in\/(plex|silo)(\/poll)?$/)
    if (signIn && !signIn[2]) return json(accountStart(signIn[1]), 201)
    if (signIn) {
      if (!accounts.some(account => account.kind === signIn[1]))
        return json(
          { error: "This account is not linked to curatebrr. Sign in with your password, then link it from Account." },
          403
        )
      authenticated = true
      return json({ username: "owner" })
    }
    if (path === "/auth/sign-in/cancel") return new Response(null, { status: 204 })
    if (!authenticated) return json({ error: "Unauthorized" }, 401)
    if (path === "/api/auth/requesters") return json([])
    if (path === "/api/requests/sources") return json({})
    if (path === "/api/auth/accounts") return json({ items: accounts })
    const link = path.match(/^\/api\/auth\/accounts\/(plex|silo)(\/poll)?$/)
    if (link && init?.method === "DELETE") {
      accounts = accounts.filter(account => account.kind !== link[1])
      return new Response(null, { status: 204 })
    }
    if (link && init?.method === "PUT") {
      accounts = [...accounts.filter(account => account.kind !== "silo"), siloAccount]
      return json({ items: accounts })
    }
    if (link && !link[2]) return json(accountStart(link[1]), 201)
    if (link && link[1] === "plex") {
      accounts = [plexAccount, ...accounts.filter(account => account.kind !== "plex")]
      return json({ items: accounts })
    }
    if (link)
      return json({
        username: "soren",
        serverName: "Silo",
        profiles: [
          { id: "p1", name: "Soren" },
          { id: "p2", name: "Kids" },
        ],
      })
    if (path === "/api/people/linked")
      return linkedStatus === 200
        ? json({ items: accounts.length ? [{ id: 7, name: "owner", accounts }] : [] })
        : json({ error: "People unavailable" }, linkedStatus)
    if (path.startsWith("/api/ui/activity?"))
      return json({
        items: [],
        summary: { confirmedToday: 0, awaitingConfirmation: 0, held: 0, mismatches: 0 },
        arrs: [],
        servers: [],
      })
    if (path === "/api/discover") return json({ status: "unavailable", rows: [] })
    if (path === "/api/streams") return json({ items: [], servers: [], count: 0 })
    if (path === "/api/connections") return json([])
    if (path === "/api/servers") return json({ items: [] })
    if (path === "/api/mismatches") return json({ items: [], lastCompare: null, unanswered: [] })
    if (path === "/api/auth/me")
      return ownerStatus === 200 ? json({ username: "owner", apiKeySet }) : json({ error: "Unavailable" }, ownerStatus)
    if (path === "/api/auth/api-key") {
      apiKeySet = true
      return json({ key: `integration-key-${++nextKey}` })
    }
    if (path === "/api/auth/sign-out") {
      if (signOutStatus === 0) throw new TypeError("network down")
      if (signOutStatus === 500) return json({ error: "Sign-out failed" }, 500)
      authenticated = false
      return signOutStatus === 401 ? json({ error: "Unauthorized" }, 401) : new Response(null, { status: 204 })
    }
    throw new Error(`Unexpected request: ${path}`)
  })
  vi.stubGlobal("fetch", fetch)
  return {
    fetch,
    requests,
    expire: () => {
      authenticated = false
    },
    claimOwner: () => {
      hasOwner = true
    },
    linkPlex: () => {
      accounts = [plexAccount]
    },
  }
}

function openApp(path = "/", cachedOwner?: { username: string; apiKeySet: boolean }) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  if (cachedOwner) queryClient.setQueryData(ownerOptions.queryKey, cachedOwner)
  const history = createMemoryHistory({ initialEntries: [path] })
  const router = createAppRouter(history, queryClient)
  const view = render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return { router, queryClient, unmount: view.unmount }
}

function enterCredentials(password: string) {
  fireEvent.change(screen.getByLabelText("Username"), { target: { value: " owner " } })
  fireEvent.change(screen.getByLabelText("Password", { exact: true }), { target: { value: password } })
}

test("first run routes to setup and creates the owner through the form", async () => {
  const server = serveAuth({ owner: false })
  const { router } = openApp()
  expect(await screen.findByRole("heading", { name: "Create owner account" })).toBeTruthy()
  expect(router.state.location.pathname).toBe("/setup")
  enterCredentials("correct password")
  fireEvent.change(screen.getByLabelText("Confirm password"), { target: { value: "correct password" } })
  fireEvent.click(screen.getByRole("button", { name: "Create owner account" }))
  expect(await screen.findByRole("heading", { name: "Home", level: 1 })).toBeTruthy()
  expect(server.requests).toContainEqual({
    path: "/auth/setup",
    body: { username: "owner", password: "correct password" },
  })
})

test("the signed-in root opens Home and navigation opens Activity", async () => {
  serveAuth({ signedIn: true })
  const { router } = openApp()
  await screen.findByRole("heading", { name: "Home", level: 1 })
  expect(router.state.location.pathname).toBe("/")
  expect(router.history.length).toBe(1)
  const nav = () => within(screen.getByRole("navigation", { name: "Primary" }))
  expect(nav().getByRole("link", { name: "Home" }).getAttribute("aria-current")).toBe("page")
  expect(nav().getByRole("link", { name: "Discover" }).getAttribute("href")).toBe("/discover")
  expect(screen.getByRole("banner").querySelector("a[href='/search']")).toBeTruthy()
  fireEvent.click(nav().getByRole("link", { name: "Activity" }))
  await screen.findByRole("heading", { name: "Activity" })
  expect(router.state.location.pathname).toBe("/activity")
  expect(nav().getByRole("link", { name: "Activity" }).getAttribute("aria-current")).toBe("page")
  expect(nav().getByRole("link", { name: "Home" }).getAttribute("aria-current")).toBeNull()
})

test("the sidebar groups Home with discovery, then watching, then upkeep, then setup", async () => {
  serveAuth({ signedIn: true })
  openApp()
  await screen.findByRole("heading", { name: "Home", level: 1 })
  const links = within(screen.getByRole("navigation", { name: "Workspace navigation" })).getAllByRole("link")
  expect(links.map(link => link.textContent)).toEqual([
    "Home",
    "Discover",
    "Search",
    "Requests",
    "Playing",
    "Play stats",
    "Users",
    "Activity",
    "Mismatches",
    "Media servers",
    "Connections",
    "Account",
  ])
  expect(links.filter(link => link.classList.contains("group")).map(link => link.textContent)).toEqual([
    "Playing",
    "Activity",
    "Connections",
  ])
  const tabs = within(screen.getByRole("navigation", { name: "Primary" }))
  expect(tabs.getAllByRole("link").map(link => link.textContent)).toEqual([
    "Home",
    "Discover",
    "Requests",
    "Stats",
    "Activity",
  ])
})

test("an expired session at Home clears cached queries and returns to sign-in", async () => {
  const server = serveAuth({ signedIn: true })
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input) === "/api/auth/me") {
        server.expire()
        return Promise.resolve(new Response(null, { status: 401 }))
      }
      return server.fetch(input, init)
    })
  )
  const { router, queryClient } = openApp()
  queryClient.setQueryData(["private"], { title: "Cached owner data" })
  await screen.findByRole("heading", { name: "Sign in" })
  expect(router.state.location.pathname).toBe("/sign-in")
  expect(queryClient.getQueryData(["private"])).toBeUndefined()
})

test("setup validates password confirmation before sending credentials", async () => {
  const server = serveAuth({ owner: false })
  openApp("/setup")
  await screen.findByRole("heading", { name: "Create owner account" })
  enterCredentials("correct password")
  fireEvent.change(screen.getByLabelText("Confirm password"), { target: { value: "different" } })
  fireEvent.click(screen.getByRole("button", { name: "Create owner account" }))
  expect(await screen.findByRole("alert")).toHaveProperty("textContent", "Passwords do not match.")
  expect(server.requests.some(request => request.path === "/auth/setup")).toBe(false)
})

test("an existing owner routes setup to sign-in and wrong passwords show a useful error", async () => {
  serveAuth()
  const { router } = openApp("/setup")
  expect(await screen.findByRole("heading", { name: "Sign in" })).toBeTruthy()
  expect(router.state.location.pathname).toBe("/sign-in")
  enterCredentials("wrong password")
  fireEvent.click(screen.getByRole("button", { name: "Sign in" }))
  expect(await screen.findByRole("alert")).toHaveProperty("textContent", "Username or password is incorrect.")
  expect(router.state.location.pathname).toBe("/sign-in")
})

test("setup handles an owner being created in another browser", async () => {
  const server = serveAuth({ owner: false })
  openApp("/setup")
  await screen.findByRole("heading", { name: "Create owner account" })
  server.claimOwner()
  enterCredentials("correct password")
  fireEvent.change(screen.getByLabelText("Confirm password"), { target: { value: "correct password" } })
  fireEvent.click(screen.getByRole("button", { name: "Create owner account" }))
  expect(await screen.findByRole("alert")).toHaveProperty(
    "textContent",
    "An owner account already exists. Sign in with that account."
  )
  fireEvent.click(screen.getByRole("link", { name: "Go to sign-in" }))
  expect(await screen.findByRole("heading", { name: "Sign in" })).toBeTruthy()
})

test("sign-in returns to a mismatch deep link with its query and fragment", async () => {
  serveAuth()
  const { router } = openApp("/mismatches?state=open#arrival")
  await screen.findByRole("heading", { name: "Sign in" })
  enterCredentials("correct password")
  fireEvent.click(screen.getByRole("button", { name: "Sign in" }))
  expect(await screen.findByRole("heading", { name: "Mismatches" })).toBeTruthy()
  expect(router.state.location.href).toBe("/mismatches?state=open#arrival")
})

test.each([
  "https://example.com/mismatches",
  "//example.com/mismatches",
  "/folder/..//example.com/mismatches",
  "/\\example.com/mismatches",
  "/\n/example.com/mismatches",
  "/sign-in",
  "/setup",
])("sign-in rejects an unsafe or authentication return target %s", async returnTo => {
  serveAuth()
  const { router } = openApp(`/sign-in?returnTo=${encodeURIComponent(returnTo)}`)
  await screen.findByRole("heading", { name: "Sign in" })
  enterCredentials("correct password")
  fireEvent.click(screen.getByRole("button", { name: "Sign in" }))
  expect(await screen.findByRole("heading", { name: "Home", level: 1 })).toBeTruthy()
  expect(router.state.location.pathname).toBe("/")
})

test("sign-in opens the protected screen and sign-out returns to sign-in", async () => {
  serveAuth()
  const { router } = openApp()
  await screen.findByRole("heading", { name: "Sign in" })
  enterCredentials("correct password")
  fireEvent.click(screen.getByRole("button", { name: "Sign in" }))
  expect(await screen.findByRole("heading", { name: "Home", level: 1 })).toBeTruthy()
  fireEvent.click(within(screen.getByRole("complementary")).getByRole("button", { name: "Sign out" }))
  expect(await screen.findByRole("heading", { name: "Sign in" })).toBeTruthy()
  expect(router.state.location.pathname).toBe("/sign-in")
})

test("unavailable auth status fails closed without retry instructions", async () => {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(null, { status: 500 }))
  )
  openApp()
  expect(await screen.findByRole("heading", { name: "Unable to check sign-in" })).toBeTruthy()
  expect(screen.getByText("Sign-in is currently unavailable.")).toBeTruthy()
  expect(screen.queryByRole("button", { name: "Generate API key" })).toBeNull()
})

test("API keys rotate without rendering a secret or retaining it in the query cache", async () => {
  const writeText = vi.fn().mockResolvedValue(undefined)
  vi.stubGlobal("navigator", Object.assign(Object.create(navigator), { clipboard: { writeText } }))
  const server = serveAuth({ signedIn: true })
  const { router, queryClient } = openApp("/account")
  await screen.findByText("Signed in as owner.")
  fireEvent.click(screen.getByRole("button", { name: "Generate API key" }))
  fireEvent.click(await screen.findByRole("button", { name: "Copy API key" }))
  await screen.findByText("Copied")
  expect(writeText).toHaveBeenCalledWith("integration-key-1")
  expect(document.body.innerHTML).not.toContain("integration-key-1")
  expect(screen.queryByDisplayValue("integration-key-1")).toBeNull()
  expect(
    JSON.stringify(
      queryClient
        .getQueryCache()
        .getAll()
        .map(query => query.state.data)
    )
  ).not.toContain("integration-key-1")
  expect(queryClient.getMutationCache().getAll()).toHaveLength(0)
  fireEvent.click(screen.getByRole("button", { name: "Close panel" }))
  fireEvent.click(screen.getByRole("button", { name: "Rotate API key" }))
  expect(screen.queryByRole("button", { name: "Copy API key" })).toBeNull()
  fireEvent.click(
    within(await screen.findByRole("dialog", { name: "Rotate API key?" })).getByRole("button", {
      name: "Rotate API key",
    })
  )
  await waitFor(() => expect(server.requests.filter(request => request.path === "/api/auth/api-key")).toHaveLength(2))
  fireEvent.click(await screen.findByRole("button", { name: "Copy API key" }))
  await waitFor(() => expect(writeText).toHaveBeenLastCalledWith("integration-key-2"))
  expect(document.body.innerHTML).not.toContain("integration-key-2")
  fireEvent.click(screen.getByRole("button", { name: "Close panel" }))
  expect(screen.queryByDisplayValue("integration-key-2")).toBeNull()
  fireEvent.click(within(screen.getByRole("complementary")).getByRole("button", { name: "Sign out" }))
  await screen.findByRole("heading", { name: "Sign in" })
  expect(screen.queryByRole("textbox", { name: "API key" })).toBeNull()
  await router.navigate({ to: "/" })
  expect(screen.queryByRole("textbox", { name: "API key" })).toBeNull()
})

test("an existing API key requires confirmation after reloading the account", async () => {
  const server = serveAuth({ signedIn: true })
  const first = openApp("/account")
  fireEvent.click(await screen.findByRole("button", { name: "Generate API key" }))
  await screen.findByRole("button", { name: "Copy API key" })
  first.unmount()
  openApp("/account")
  fireEvent.click(await screen.findByRole("button", { name: "Rotate API key" }))
  const dialog = await screen.findByRole("dialog", { name: "Rotate API key?" })
  expect(server.requests.filter(request => request.path === "/api/auth/api-key")).toHaveLength(1)
  fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }))
  expect(server.requests.filter(request => request.path === "/api/auth/api-key")).toHaveLength(1)
  fireEvent.click(screen.getByRole("button", { name: "Rotate API key" }))
  fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Rotate API key" }))
  await screen.findByRole("button", { name: "Copy API key" })
  expect(server.requests.filter(request => request.path === "/api/auth/api-key")).toHaveLength(2)
})

test("API key state stays visible during an owner refetch", async () => {
  const server = serveAuth({ signedIn: true, apiKeySet: false })
  const { queryClient } = openApp("/account")
  await screen.findByText("Signed in as owner.")
  await screen.findByRole("button", { name: "Generate API key" })
  let refetching = false
  let resolveOwner!: (response: Response) => void
  const response = new Promise<Response>(resolve => {
    resolveOwner = resolve
  })
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input) !== "/api/auth/me") return server.fetch(input, init)
      refetching = true
      return response
    })
  )
  let refetch!: Promise<void>
  await act(async () => {
    refetch = queryClient.refetchQueries({ queryKey: ownerOptions.queryKey })
    // Let Query's scheduled observer notification render the pending refetch.
    await new Promise(resolve => setTimeout(resolve, 0))
  })
  expect(refetching).toBe(true)
  expect(screen.getByRole("button", { name: "Generate API key" })).toBeTruthy()
  expect(screen.getByText("Write-only")).toBeTruthy()
  expect(screen.queryByText("API key set.")).toBeNull()
  await act(async () => {
    resolveOwner(new Response(JSON.stringify({ username: "owner", apiKeySet: true })))
    await refetch
  })
  await screen.findByRole("button", { name: "Rotate API key" })
  expect(screen.getByText("•••• · Set")).toBeTruthy()
  expect(screen.getByText("API key set.")).toBeTruthy()
})

test.each(["loading", "failed", "missing flag", "cached failed"])(
  "unknown API key state requires confirmation: %s",
  async state => {
    const server = serveAuth({ signedIn: true })
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        if (String(input) !== "/api/auth/me") return server.fetch(input, init)
        if (state.endsWith("loading")) return new Promise<Response>(() => {})
        return Promise.resolve(
          new Response(JSON.stringify({ username: "owner" }), { status: state.endsWith("failed") ? 500 : 200 })
        )
      })
    )
    openApp("/account", state.startsWith("cached") ? { username: "owner", apiKeySet: false } : undefined)
    fireEvent.click(await screen.findByRole("button", { name: "Rotate API key" }))
    await screen.findByRole("dialog", { name: "Rotate API key?" })
    expect(server.requests.some(request => request.path === "/api/auth/api-key")).toBe(false)
  }
)

test("a lost generation response requires confirmation before another attempt", async () => {
  const server = serveAuth({ signedIn: true })
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const response = await server.fetch(input, init)
      if (String(input) === "/api/auth/api-key") throw new Error("Response lost after saving the key")
      return response
    })
  )
  openApp("/account")
  fireEvent.click(await screen.findByRole("button", { name: "Generate API key" }))
  await screen.findByText("Could not generate an API key. Close this dialog and try again.")
  fireEvent.click(screen.getByRole("button", { name: "Close panel" }))
  fireEvent.click(await screen.findByRole("button", { name: "Rotate API key" }))
  await screen.findByRole("dialog", { name: "Rotate API key?" })
  expect(server.requests.filter(request => request.path === "/api/auth/api-key")).toHaveLength(1)
})

test("a rejected clipboard offers a key download without rendering the secret", async () => {
  const writeText = vi.fn().mockRejectedValue(new Error("Clipboard unavailable"))
  vi.stubGlobal("navigator", Object.assign(Object.create(navigator), { clipboard: { writeText } }))
  const createObjectURL = vi.fn().mockReturnValue("blob:key-download")
  const revokeObjectURL = vi.fn()
  vi.stubGlobal(
    "URL",
    class extends URL {
      static createObjectURL = createObjectURL
      static revokeObjectURL = revokeObjectURL
    }
  )
  const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (this: HTMLAnchorElement) {
    expect(this.download).toBe("curatebrr-api-key.txt")
    expect(this.href).toBe("blob:key-download")
  })
  try {
    serveAuth({ signedIn: true })
    openApp("/account")
    fireEvent.click(await screen.findByRole("button", { name: "Generate API key" }))
    fireEvent.click(await screen.findByRole("button", { name: "Copy API key" }))
    fireEvent.click(await screen.findByRole("button", { name: "Download key" }))
    expect(createObjectURL).toHaveBeenCalledOnce()
    expect(click).toHaveBeenCalledOnce()
    expect(revokeObjectURL).toHaveBeenCalledWith("blob:key-download")
    expect(document.body.innerHTML).not.toContain("integration-key-1")
    fireEvent.click(screen.getByRole("button", { name: "Close panel" }))
    expect(screen.queryByRole("button", { name: "Download key" })).toBeNull()
  } finally {
    click.mockRestore()
  }
})

test("an expired session encountered by a protected request returns to sign-in", async () => {
  const server = serveAuth({ signedIn: true })
  const { router } = openApp("/account")
  await screen.findByText("Signed in as owner.")
  server.expire()
  fireEvent.click(screen.getByRole("button", { name: "Generate API key" }))
  expect(await screen.findByRole("heading", { name: "Sign in" })).toBeTruthy()
  expect(router.state.location.pathname).toBe("/sign-in")
})

for (const from of ["sidebar", "Account"] as const) {
  const signOutButton = () =>
    from === "sidebar"
      ? within(screen.getByRole("complementary")).getByRole("button", { name: "Sign out" })
      : within(screen.getByRole("region", { name: "Session" })).getByRole("button", { name: "Sign out" })

  test(`a sign-out the server refuses from ${from} keeps the owner signed in and says so`, async () => {
    serveAuth({ signedIn: true, signOutStatus: 500 })
    const { router } = openApp("/account")
    await screen.findByText("Signed in as owner.")
    fireEvent.click(signOutButton())
    expect((await screen.findByRole("alert")).textContent).toBe("Sign-out failed. Try again.")
    expect(router.state.location.pathname).toBe("/account")
    expect(screen.getByText("Signed in as owner.")).toBeTruthy()
  })

  test(`a sign-out from ${from} that cannot reach the server says to check the connection`, async () => {
    serveAuth({ signedIn: true, signOutStatus: 0 })
    const { router } = openApp("/account")
    await screen.findByText("Signed in as owner.")
    fireEvent.click(signOutButton())
    expect((await screen.findByRole("alert")).textContent).toBe("Request failed. Check the connection and try again.")
    expect(router.state.location.pathname).toBe("/account")
  })

  test(`a sign-out from ${from} with an expired session returns to sign-in`, async () => {
    serveAuth({ signedIn: true, signOutStatus: 401 })
    const { router } = openApp("/account")
    await screen.findByText("Signed in as owner.")
    fireEvent.click(signOutButton())
    expect(await screen.findByRole("heading", { name: "Sign in" })).toBeTruthy()
    expect(router.state.location.pathname).toBe("/sign-in")
  })
}

test("an account the server fails to load says so", async () => {
  serveAuth({ signedIn: true, ownerStatus: 500 })
  const { router } = openApp("/account")
  expect((await screen.findByRole("alert")).textContent).toBe("Could not load your account. Reload to try again.")
  expect(router.state.location.pathname).toBe("/account")
})

test("the sign-in page offers Plex and no Silo", async () => {
  serveAuth()
  openApp("/sign-in")
  await screen.findByRole("heading", { name: "Sign in" })
  expect(screen.getByText("Use your curatebrr password or a linked account.")).toBeTruthy()
  expect(screen.getByRole("button", { name: "Sign in with Plex" })).toBeTruthy()
  expect(screen.queryByRole("button", { name: "Sign in with Silo" })).toBeNull()
  expect(screen.queryByText(/Silo/)).toBeNull()
})

test("sign-in with Plex refuses an unlinked account and signs in a linked one", async () => {
  const server = serveAuth()
  const { router } = openApp("/sign-in")
  await screen.findByRole("heading", { name: "Sign in" })
  const plexWindow = { closed: false, location: { href: "about:blank" }, close: vi.fn(), focus: vi.fn() }
  const open = vi.spyOn(window, "open").mockReturnValue(plexWindow as unknown as Window)
  fireEvent.click(screen.getByRole("button", { name: "Sign in with Plex" }))
  expect(open).toHaveBeenCalledTimes(1)
  expect(await screen.findByText("Allow curatebrr in the Plex window.", { exact: false })).toBeTruthy()
  expect(plexWindow.location.href).toBe("https://app.plex.tv/auth#?code=PLEXCODE")
  expect(screen.queryByText("PLEXCODE")).toBeNull()
  fireEvent.click(screen.getByRole("link", { name: "Show Plex" }))
  expect(plexWindow.focus).toHaveBeenCalled()
  expect(await screen.findByRole("alert")).toHaveProperty(
    "textContent",
    "This account is not linked to curatebrr. Sign in with your password, then link it from Account."
  )
  expect(router.state.location.pathname).toBe("/sign-in")
  expect(await screen.findByRole("button", { name: "Sign in with Plex" })).toBeTruthy()

  expect(plexWindow.close).toHaveBeenCalled()

  server.linkPlex()
  fireEvent.click(screen.getByRole("button", { name: "Sign in with Plex" }))
  expect(await screen.findByRole("heading", { name: "Home", level: 1 })).toBeTruthy()
  open.mockRestore()
  expect(server.requests.map(request => request.path)).toContain("/auth/sign-in/plex/poll")
})

test("Account links Plex, links chosen Silo profiles and unlinks", async () => {
  const server = serveAuth({ signedIn: true })
  openApp("/account")
  const section = within(await screen.findByRole("region", { name: "Linked accounts" }))
  expect(await section.findAllByText("Not linked")).toHaveLength(2)
  const open = vi.spyOn(window, "open").mockReturnValue(null)
  fireEvent.click(section.getByRole("button", { name: "Link Plex" }))
  expect(open).toHaveBeenCalledTimes(1)
  expect(await section.findByText("on Friend, Home")).toBeTruthy()
  open.mockRestore()
  fireEvent.click(section.getByRole("button", { name: "Link Silo" }))
  const choice = await section.findByRole("group", { name: "Signed in to Silo as soren. Which profiles are yours?" })
  const link = within(choice).getByRole("button", { name: "Link profiles" })
  expect(link).toHaveProperty("disabled", true)
  fireEvent.click(within(choice).getByRole("checkbox", { name: "Soren" }))
  fireEvent.click(within(choice).getByRole("button", { name: "Link profile" }))
  expect(await section.findByText("Soren on Silo")).toBeTruthy()
  expect(server.requests).toContainEqual({ path: "/api/auth/accounts/silo", body: { profiles: ["p1"] } })
  fireEvent.click(section.getByRole("button", { name: "Unlink Plex" }))
  await waitFor(() => expect(section.getAllByText("Not linked")).toHaveLength(1))
  expect(section.getByRole("button", { name: "Link Plex" })).toBeTruthy()
})

test.each([
  ["linked", 200],
  ["none", 200],
  ["failed", 500],
] as const)("Viewers lists people who linked accounts: %s", async (state, status) => {
  const server = serveAuth({ signedIn: true, linkedStatus: status })
  if (state === "linked") server.linkPlex()
  openApp("/viewers")
  await screen.findByRole("heading", { name: "Users", level: 1 })
  if (state === "linked") {
    const person = within(await screen.findByRole("region", { name: "owner" }))
    expect(person.getByText("Plex account")).toBeTruthy()
    expect(person.getByText("Home")).toBeTruthy()
    expect(person.getByText("Recorded")).toBeTruthy()
    expect(person.getByText("Also covers Friend; curatebrr has recorded no plays there.")).toBeTruthy()
    expect(person.getByRole("link", { name: "Play stats" }).getAttribute("href")).toBe("/stats?person=7")
  } else if (state === "none") {
    expect(await screen.findByRole("heading", { name: "No one has linked accounts yet" })).toBeTruthy()
    expect(screen.getByRole("link", { name: "Open Account" }).getAttribute("href")).toBe("/account")
  } else {
    expect(within(await screen.findByRole("alert")).getByRole("button", { name: "Try again" })).toBeTruthy()
    expect(screen.queryByText("No one has linked accounts yet")).toBeNull()
  }
})
