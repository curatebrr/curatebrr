import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router"
import { act, fireEvent, render, screen, within, waitFor } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { createAppRouter } from "@/router"
import { ownerGroups } from "@/test/groups"

afterEach(() => vi.unstubAllGlobals())

async function visit(status: string, tv = false, removed = false) {
  const item = { kind: tv ? "tv" : "movie", titleId: 42, title: "Snow", year: 2025, ...(tv && { seasons: [0, 1, 2] }) }
  const receipt = { ...item, id: "mine", status, ...(tv && { seasons: [1] }) }
  let paused = false
  const calls: string[] = []
  const posts: unknown[] = []
  const rows = [{ ...receipt, id: "other", titleId: 43, status: "declined" }]
  if (status !== "new") rows.push(receipt)
  vi.stubGlobal("fetch", async (path: string, init?: RequestInit) => {
    calls.push(path)
    if (path === "/api/household/sign-out") return new Response(null, { status: 204 })
    if (path === "/auth/status" && calls.includes("/api/household/sign-out"))
      return Response.json({ authenticated: false, setupRequired: false })
    if (path === "/api/household/screens")
      return Response.json({ paused, discover: !paused, downloads: !paused, movies: !tv, tv })
    if (path === "/auth/status")
      return Response.json({
        authenticated: true,
        setupRequired: false,
        requester: { username: "alex", movies: !tv, tv },
      })
    if (path === "/api/household/requests") {
      if (init?.method === "POST") {
        posts.push(JSON.parse(String(init.body)))
        rows.push({ ...receipt, status: "pending" })
        return Response.json({ error: "owner-only details" }, { status: 503 })
      }
      return Response.json(rows)
    }
    if (path.startsWith("/api/household/discover?")) return Response.json([item])
    if (path.startsWith("/api/household/title?"))
      return Response.json({ ...item, ...(removed && { pastRequests: ["mine"] }) })
    return Response.json({}, { status: 403 })
  })
  const client = new QueryClient()
  const router = createAppRouter(createMemoryHistory({ initialEntries: ["/connections?edit=owner-only"] }), client)
  const { unmount } = render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  await screen.findByRole("heading", { name: "Discover" })
  expect(router.state.location.href).toBe("/household")
  const open = async () => {
    fireEvent.click(await screen.findByRole("button", { name: "View Snow" }))
    const modal = within(await screen.findByRole("dialog"))
    await modal.findByText(/2025/)
    return modal
  }
  const modal = await open()
  expect(calls.every(path => path === "/auth/status" || path.startsWith("/api/household/"))).toBe(true)
  expect(!!screen.queryByRole("heading", { name: "New downloads" })).toBe(status === "available")
  function revisit(isPaused: boolean) {
    paused = isPaused
    fireEvent(document, new Event("visibilitychange", { bubbles: true }))
  }
  return { modal, posts, open, client, unmount, calls, router, revisit }
}

test.each(["pending", "declined", "approved", "available"])(
  "a %s request shows status without a second submission",
  async status => {
    const { modal } = await visit(status)
    expect(modal.getByText(status[0].toUpperCase() + status.slice(1))).toBeTruthy()
    expect(modal.queryByRole("button", { name: "Request" })).toBeNull()
    expect(document.body.textContent).not.toMatch(/retry|try again|owner-only/i)
  }
)

test("a removed copy allows a new request", async () => {
  const { modal } = await visit("approved", false, true)
  expect(modal.getByText("Previous request · Movie")).toBeTruthy()
  expect(modal.getByRole("button", { name: "Request" })).toBeTruthy()
})

test("a covered season has no action but additional seasons remain available", async () => {
  const { modal } = await visit("approved", true)
  fireEvent.click(modal.getByLabelText("Season 1"))
  expect(modal.queryByRole("button", { name: "Request" })).toBeNull()
  fireEvent.click(modal.getByLabelText("Season 2"))
  expect(modal.getByRole("button", { name: "Request" })).toBeTruthy()
})

test("a lost response never retries and reopening shows the saved private decision", async () => {
  const { modal, posts, open } = await visit("new")
  fireEvent.click(modal.getByRole("button", { name: "Request" }))
  await modal.findByRole("alert")
  expect(document.body.textContent).not.toMatch(/retry|try again|owner-only/i)
  expect(modal.queryByRole("button", { name: "Request" })).toBeNull()
  fireEvent.click(modal.getByRole("button", { name: "Close panel" }))
  const next = await open()
  await waitFor(() => expect(next.getByText("Pending")).toBeTruthy())
  expect(next.queryByRole("button", { name: "Request" })).toBeNull()
  expect(posts).toEqual([{ kind: "movie", titleId: 42, submissionId: expect.any(String) }])
})

test.each(["mine", "another"])("a delayed receipt preserves a newer decision for %s", async id => {
  const { modal, client } = await visit("new")
  const key = ["household", "alex", "requests"]
  const receipt = { titleId: 42, kind: "movie", id: "mine", title: "Snow", status: "pending" }
  const newer = { ...receipt, id, titleId: id === "mine" ? 42 : 44, status: "approved" }
  const expected = id === "mine" ? [newer] : [receipt, newer]
  let finish!: (response: Response) => void
  const pending = new Promise<Response>(resolve => {
    finish = resolve
  })
  let release!: () => void
  const refresh = new Promise<void>(resolve => {
    release = resolve
  })
  vi.stubGlobal("fetch", async (_path: string, init?: RequestInit) => {
    if (init?.method === "POST") return pending
    await refresh
    return Response.json(expected)
  })
  fireEvent.click(modal.getByRole("button", { name: "Request" }))
  client.setQueryData(key, [newer])
  await act(async () => {
    finish(Response.json([receipt]))
  })
  await screen.findByRole("heading", { name: "My requests" })
  const interim = client.getQueryData(key)
  await act(async () => release())
  expect(interim).toEqual(expected)
})

test.each([false, true])(
  "a late receipt cannot repopulate cleared history (same username restored %s)",
  async restored => {
    const { modal, client, unmount } = await visit("new")
    let finish!: (response: Response) => void
    const pending = new Promise<Response>(resolve => {
      finish = resolve
    })
    const send = vi.fn(() => pending)
    vi.stubGlobal("fetch", send)
    fireEvent.click(modal.getByRole("button", { name: "Request" }))
    expect(send).toHaveBeenCalledOnce()
    client.clear()
    unmount()
    const key = ["household", "alex", "requests"]
    if (restored) client.setQueryData(key, [])
    await act(async () => {
      finish(Response.json([{ titleId: 42, kind: "movie", id: "old", title: "Snow", status: "pending" }]))
    })
    expect(client.getQueryCache().getAll()).toHaveLength(restored ? 1 : 0)
    expect(client.getQueryData(key)).toEqual(restored ? [] : undefined)
    expect(send).toHaveBeenCalledOnce()
  }
)

test("submitting the same search after an outage reads titles again without writing", async () => {
  const { modal } = await visit("new")
  fireEvent.click(modal.getByRole("button", { name: "Close panel" }))
  const search = vi
    .fn()
    .mockResolvedValueOnce(Response.json({}, { status: 503 }))
    .mockResolvedValueOnce(Response.json([]))
  vi.stubGlobal("fetch", search)
  fireEvent.change(screen.getByRole("searchbox"), { target: { value: "Snow" } })
  const submit = within(screen.getByRole("main")).getByRole("button", { name: "Search" })
  fireEvent.click(submit)
  await screen.findByText("Search is unavailable right now.")
  fireEvent.click(submit)
  await screen.findByText("No matching titles.")
  expect(search).toHaveBeenCalledTimes(2)
  for (const [url, init] of search.mock.calls) {
    expect(url).toBe("/api/household/search?kind=movie&term=Snow")
    expect(init.method ?? "GET").toBe("GET")
  }
})

test("requester sign-out releases private reads before resetting the cache", async () => {
  const { calls, router, client } = await visit("available")
  fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" })
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  fireEvent.click(screen.getByRole("button", { name: "Sign out" }))
  await waitFor(() => expect(router.state.location.pathname).toBe("/sign-in"))
  expect(calls).toContain("/api/household/sign-out")
  expect(calls.slice(calls.indexOf("/api/household/sign-out") + 1).filter(path => path.startsWith("/api/"))).toEqual([])
  expect(
    client
      .getQueryCache()
      .getAll()
      .filter(query => query.queryKey.includes("alex"))
  ).toEqual([])
})

test.each(["alex", "blair"])("a session for %s that returns during sign-out opens only their requests", async name => {
  const { calls, client, revisit } = await visit("pending")
  fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" })
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  const serve = window.fetch
  const checks: ((username: string) => void)[] = []
  vi.stubGlobal("fetch", (path: string, init?: RequestInit) => {
    if (path !== "/auth/status") return serve(path, init)
    return new Promise<Response>(resolve => {
      checks.push(username =>
        resolve(
          Response.json({
            authenticated: true,
            setupRequired: false,
            requester: { username, movies: true, tv: false },
          })
        )
      )
    })
  })
  const answer = (check: number, username: string) =>
    act(async () => {
      checks[check](username)
      await new Promise(resolve => setTimeout(resolve, 20))
    })
  revisit(false)
  await waitFor(() => expect(checks).toHaveLength(1))
  fireEvent.click(screen.getByRole("button", { name: "Sign out" }))
  await waitFor(() => expect(checks).toHaveLength(2))
  calls.length = 0
  await answer(0, "alex")
  expect(document.body.textContent).toBe("Closing session…")
  await answer(1, name)
  expect(document.body.textContent).toBe("Closing session…")
  expect(calls).toEqual([])
  await answer(2, name)
  await screen.findByRole("heading", { name: "Discover" })
  expect(screen.getByRole("banner").textContent).toContain(name)
  expect(checks).toHaveLength(3)
  const cached = JSON.stringify(
    client
      .getQueryCache()
      .getAll()
      .map(query => [query.queryKey, query.state.data])
  )
  if (name !== "alex") expect(document.body.textContent + cached).not.toContain("alex")
})

test("a requester session that returns when the owner signs out opens no owner screen", async () => {
  const calls: string[] = []
  let owner = true
  vi.stubGlobal("fetch", async (input: string) => {
    const path = input.split("?")[0]
    calls.push(path)
    if (path === "/auth/status")
      return Response.json({
        authenticated: true,
        setupRequired: false,
        ...(owner ? { groups: ownerGroups() } : { requester: { username: "blair", movies: true, tv: false } }),
      })
    if (path === "/api/auth/me") return Response.json({ username: "the-owner" })
    if (path === "/api/auth/sign-out") {
      owner = false
      return new Response(null, { status: 204 })
    }
    if (path === "/api/household/screens")
      return Response.json({ paused: false, discover: false, downloads: false, movies: true, tv: false })
    if (path === "/api/household/requests") return Response.json([])
    return Response.json({}, { status: 503 })
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const router = createAppRouter(createMemoryHistory({ initialEntries: ["/account"] }), client)
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  await screen.findByText("Signed in as the-owner.")
  fireEvent.click(screen.getAllByRole("button", { name: "Sign out" })[0])
  await screen.findByRole("navigation", { name: "Household navigation" })
  expect(router.state.location.href).toBe("/household")
  expect(document.body.textContent).toContain("blair")
  expect(document.body.textContent).not.toContain("the-owner")
  const after = calls.slice(calls.indexOf("/api/auth/sign-out") + 1)
  expect(after.filter(path => !path.startsWith("/api/household/") && path !== "/auth/status")).toEqual([])
})

test("returning to paused household requests checks the session and private screens only", async () => {
  const source = vi.fn()
  vi.stubGlobal("EventSource", source)
  const { calls, revisit } = await visit("pending")
  const before = calls.length
  revisit(true)
  await screen.findByRole("heading", { name: "Requests are paused" })
  expect(screen.queryByRole("dialog")).toBeNull()
  expect(screen.queryByRole("search")).toBeNull()
  expect(calls.slice(before).sort()).toEqual(["/api/household/screens", "/auth/status"])
  expect(source).not.toHaveBeenCalled()
})

test("an enabled household tab still refreshes its open title after checking screens", async () => {
  const { calls, revisit } = await visit("pending")
  const before = calls.length
  revisit(false)
  await waitFor(() => expect(calls.slice(before)).toContain("/api/household/title?kind=movie&titleId=42"))
  expect(calls[before]).toBe("/api/household/screens")
  expect(calls.slice(before)).toContain("/api/household/requests")
})
