import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router"
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import type { GroupResponse } from "@/lib/groups"
import { createAppRouter } from "@/router"
import { ownerGroups } from "@/test/groups"

afterEach(() => vi.unstubAllGlobals())

type Resolved = GroupResponse["resolved"]
type Change = (resolved: Resolved) => void
const empty = { items: [] }
const responses: Record<string, unknown> = {
  "/api/auth/me": { username: "owner" },
  "/api/connections": [],
  "/api/servers": empty,
  "/api/streams": { ...empty, servers: [], count: 0 },
  "/api/mismatches": { ...empty, lastCompare: null, unanswered: [] },
  "/api/ui/activity": {
    ...empty,
    summary: { confirmedToday: 0, awaitingConfirmation: 0, held: 0, mismatches: 0 },
    arrs: [],
    servers: [],
  },
  "/auth/profile-providers": empty,
}

function open(start: string, change: Change = () => undefined) {
  const groups = ownerGroups()
  change(groups.resolved)
  const session = { active: true, returns: false, statusCode: 200, groupsStatus: 200, status: Promise.resolve() }
  const reads: string[] = []
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    const path = String(input).split("?")[0]
    reads.push(path)
    if (path === "/auth/status") {
      await session.status
      if (session.statusCode !== 200) return new Response(null, { status: session.statusCode })
      return Response.json({
        setupRequired: false,
        authenticated: session.active,
        groups: session.active ? groups : undefined,
      })
    }
    if (path === "/auth/sign-in") {
      session.active = true
      return Response.json({ username: "owner" })
    }
    if (path === "/api/auth/sign-out") {
      session.active = session.returns
      return new Response(null, { status: 204 })
    }
    if (path.startsWith("/api/") && !session.active) return new Response(null, { status: 401 })
    if (path === "/api/groups")
      return session.groupsStatus === 200
        ? Response.json(groups, { headers: { "Curatebrr-Sources": "selected" } })
        : new Response(null, { status: session.groupsStatus })
    if (!(path in responses)) throw new Error(`Unexpected request ${path}`)
    return Response.json(responses[path])
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const router = createAppRouter(createMemoryHistory({ initialEntries: [start] }), client)
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return { client, reads, router, session }
}

const returnToTab = () => fireEvent(window, new Event("visibilitychange"))

const incomplete =
  (group: keyof Resolved["groups"], ...options: string[]): Change =>
  ({ groups }) => {
    groups[group].state = "needsSetup"
    for (const option of options) groups[group].options[option] = "needsSetup"
  }
const missing =
  (group: keyof Resolved["groups"], option: string): Change =>
  ({ groups }) => {
    groups[group].options[option] = "needsSetup"
  }

const recentlyAddedOnly: Change = ({ groups, recentlyAdded }) => {
  groups.requests.state = groups.playback.state = "off"
  groups.refreshes.state = "needsSetup"
  for (const id in recentlyAdded) delete recentlyAdded[id]
  for (const { options } of Object.values(groups)) options.recentlyAdded = "off"
  groups.requests.options.discover = groups.requests.options.availability = "off"
  groups.refreshes.options.recentlyAdded = "needsSetup"
}
const availabilityOnly: Change = resolved => {
  recentlyAddedOnly(resolved)
  const { requests, refreshes } = resolved.groups
  requests.state = "ready"
  requests.options.availability = "needsSetup"
  refreshes.state = refreshes.options.recentlyAdded = "off"
}

test.each<[string, Change, RegExp, string]>([
  ["/activity", incomplete("refreshes", "confirmation"), /^Choose Refreshes on an Arr/, "/api/ui/activity"],
  ["/mismatches", incomplete("refreshes", "confirmation"), /^Choose Refreshes on an Arr/, "/api/mismatches"],
  ["/requests?requestId=saved", incomplete("requests"), /^Choose Requests on a Radarr/, "/api/requests"],
  ["/watching", incomplete("playback"), /^Choose Playback on a media server/, "/api/streams"],
  ["/stats", incomplete("playback", "recording"), /^Choose Playback on a media server/, "/api/stats"],
  ["/discover", missing("requests", "discover"), /^Use the TMDB API/, "/api/discover"],
  ["/servers", availabilityOnly, /^Select libraries on a media server used for Requests/, "/api/servers"],
  ["/?added=all", recentlyAddedOnly, /^Select Recently added and libraries on Plex or Silo/, "/api/recently-added"],
])("%s names the missing setup of a selected group and starts none of its reads", async (path, change, hint, own) => {
  const { reads, router } = open(path, change)
  await screen.findByRole("heading", { level: 1, name: "Needs setup" })
  expect(screen.getByText(hint)).toBeTruthy()
  expect(screen.queryByText("Turned off")).toBeNull()
  const button = screen.getAllByRole("link", { name: "Connections" }).find(link => link.closest("main"))
  expect(button?.getAttribute("href")).toBe("/connections")
  expect(router.state.location.href).toBe(path)
  expect(reads.filter(read => read.startsWith(own))).toEqual([])
})

test.each<[string, Change]>([
  [
    "/activity",
    ({ groups }) => {
      groups.refreshes.state = "off"
    },
  ],
  [
    "/stats",
    ({ groups }) => {
      groups.playback.state = "needsSetup"
      groups.playback.options.recording = "off"
    },
  ],
])("%s says Turned off when the owner switched it off", async (path, change) => {
  open(path, change)
  await screen.findByRole("heading", { level: 1, name: "Turned off" })
  expect(screen.queryByText("Needs setup")).toBeNull()
})

const bookmark = "/activity?server=silo&page=2#latest"

test("returning to a tab with an expired session signs in and comes back to the same page", async () => {
  const { client, router, session } = open(bookmark)
  await screen.findByRole("heading", { name: "Activity" })
  client.setQueryData(["private"], "owner data")
  session.active = false
  returnToTab()
  await screen.findByRole("heading", { name: "Sign in" })
  expect(screen.queryByRole("button", { name: /Settings unavailable/ })).toBeNull()
  expect(router.state.location.search).toEqual({ returnTo: bookmark })
  expect(client.getQueryData(["private"])).toBeUndefined()
  fireEvent.change(screen.getByLabelText("Username"), { target: { value: "owner" } })
  fireEvent.change(screen.getByLabelText("Password"), { target: { value: "correct password" } })
  fireEvent.click(screen.getByRole("button", { name: "Sign in" }))
  await screen.findByRole("heading", { name: "Activity" })
  expect(router.state.location.href).toBe(bookmark)
})

test("a slow session check hides the page without reporting a settings outage", async () => {
  const feeds: { onerror?: () => void }[] = []
  vi.stubGlobal(
    "EventSource",
    class extends EventTarget {
      onerror?: () => void
      close = () => undefined
      constructor() {
        super()
        feeds.push(this)
      }
    }
  )
  const { router, session } = open(bookmark)
  await screen.findByRole("heading", { name: "Activity" })
  let release: () => void = () => undefined
  session.status = new Promise(resolve => {
    release = resolve
  })
  session.active = false
  returnToTab()
  await waitFor(() => expect(router.latestLocation.pathname).toBe("/sign-in"))
  act(() => feeds[0].onerror?.())
  expect(screen.queryByRole("button", { name: /Settings unavailable/ })).toBeNull()
  await waitFor(() => expect(screen.queryByRole("heading", { name: "Activity" })).toBeNull())
  release()
  await screen.findByRole("heading", { name: "Sign in" })
  expect(router.state.location.search).toEqual({ returnTo: bookmark })
})

test("a session that is still valid returns to the page", async () => {
  const { client, router, session } = open(bookmark)
  await screen.findByRole("heading", { name: "Activity" })
  session.groupsStatus = 401
  returnToTab()
  await waitFor(() => expect(client.getQueryData(["ui", "servers"])).toBeUndefined())
  session.groupsStatus = 200
  await screen.findByRole("heading", { name: "Activity" })
  expect(router.state.location.href).toBe(bookmark)
})

test("a page read that finds the expired session keeps the return path", async () => {
  const { client, router, session } = open(bookmark)
  await screen.findByRole("heading", { name: "Activity" })
  session.active = false
  void client.invalidateQueries({ queryKey: ["ui"] })
  await screen.findByRole("heading", { name: "Sign in" })
  expect(router.state.location.search).toEqual({ returnTo: bookmark })
})

test("saving groups with an expired session returns to Connections after sign-in", async () => {
  const { router, session } = open("/connections")
  fireEvent.click(await screen.findByRole("button", { name: "Manage groups" }))
  session.active = false
  fireEvent.click(screen.getByRole("button", { name: "Save changes" }))
  await screen.findByRole("heading", { name: "Sign in" })
  expect(router.state.location.search).toEqual({ returnTo: "/connections" })
})

test("a settings outage keeps the page address and its reload action", async () => {
  const { router, session } = open(bookmark)
  await screen.findByRole("heading", { name: "Activity" })
  session.groupsStatus = 503
  returnToTab()
  await screen.findByRole("button", { name: "Settings unavailable. Reload" })
  expect(router.state.location.href).toBe(bookmark)
  session.groupsStatus = 200
  returnToTab()
  await waitFor(() => expect(screen.getByRole("heading", { name: "Activity" })).toBeTruthy())
})

const refreshesOnly: Change = ({ groups, recentlyAdded }) => {
  groups.requests.state = groups.playback.state = "off"
  for (const id in recentlyAdded) delete recentlyAdded[id]
}

test.each([
  {
    ending: "a session that comes back",
    returns: true,
    statusCode: 200,
    heading: "Activity",
    path: "/activity",
    checks: 3,
  },
  { ending: "no session", returns: false, statusCode: 200, heading: "Sign in", path: "/sign-in", checks: 1 },
  {
    ending: "an outage",
    returns: true,
    statusCode: 503,
    heading: "Unable to check sign-in",
    path: "/sign-in",
    checks: 1,
  },
])("signing out with $ending closes the page, then shows $heading", async ({ heading, path, checks, ...outcome }) => {
  const { client, reads, router, session } = open(bookmark, refreshesOnly)
  await screen.findByRole("heading", { name: "Activity" })
  client.setQueryData(["private"], "owner data")
  let release: () => void = () => undefined
  session.status = new Promise(resolve => {
    release = resolve
  })
  Object.assign(session, outcome)
  reads.length = 0
  fireEvent.click(screen.getByRole("button", { name: "Sign out" }))
  await waitFor(() => expect(reads).toContain("/auth/status"))
  expect(document.body.textContent).toBe("Closing session…")
  expect(client.getQueryData(["private"])).toBeUndefined()
  expect(reads).toEqual(["/api/auth/sign-out", "/auth/status"])
  release()
  await screen.findByRole("heading", { name: heading })
  expect(router.state.location.pathname).toBe(path)
  for (const other of ["Activity", "Sign in", "Unable to check sign-in"].filter(name => name !== heading))
    expect(screen.queryByRole("heading", { name: other })).toBeNull()
  await act(() => new Promise(resolve => setTimeout(resolve, 50)))
  expect(reads.filter(read => read === "/auth/status")).toHaveLength(checks)
})
