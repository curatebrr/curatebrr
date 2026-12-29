import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router"
import { fireEvent, render, screen, waitFor } from "@testing-library/react"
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
  "/api/mismatches": { ...empty, lastCompare: null },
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
  const session = { active: true, groupsStatus: 200 }
  const reads: string[] = []
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    const path = String(input).split("?")[0]
    reads.push(path)
    if (path === "/auth/status")
      return Response.json({
        setupRequired: false,
        authenticated: session.active,
        groups: session.active ? groups : undefined,
      })
    if (path === "/auth/sign-in") {
      session.active = true
      return Response.json({ username: "owner" })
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

test.each<[string, Change, RegExp]>([
  ["/activity", incomplete("refreshes", "confirmation", "comparison"), /^Choose Refreshes on an Arr/],
  ["/mismatches", incomplete("refreshes", "confirmation", "comparison"), /^Choose Refreshes on an Arr/],
  ["/requests?requestId=saved", incomplete("requests", "discover"), /^Choose Requests on a Radarr/],
  ["/watching", incomplete("playback", "recording"), /^Choose Playback on a media server/],
  ["/stats", incomplete("playback", "recording"), /^Choose Playback on a media server/],
  ["/discover", missing("requests", "discover"), /^Use the TMDB API/],
  [
    "/servers",
    ({ groups, ...resolved }) => {
      groups.playback.state = groups.refreshes.state = "off"
      groups.requests.options.availability = "needsSetup"
      for (const id in resolved.recentlyAdded) delete resolved.recentlyAdded[id]
      for (const { options } of Object.values(groups)) options.recentlyAdded = "off"
    },
    /^Select libraries on a media server used for Requests/,
  ],
])("%s names the missing setup of a selected group and starts none of its reads", async (path, change, hint) => {
  const { reads, router } = open(path, change)
  await screen.findByRole("heading", { level: 1, name: "Needs setup" })
  expect(screen.getByText(hint)).toBeTruthy()
  expect(screen.queryByText("Turned off")).toBeNull()
  const button = screen.getAllByRole("link", { name: "Connections" }).find(link => link.closest("main"))
  expect(button?.getAttribute("href")).toBe("/connections")
  expect(router.state.location.href).toBe(path)
  const own = { activity: "/api/ui/activity", watching: "/api/streams" }[path.slice(1)] ?? `/api${path.split("?")[0]}`
  expect(reads).not.toContain(own)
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

test("another read that finds the expired session first keeps the same return path", async () => {
  const { client, router, session } = open(bookmark)
  await screen.findByRole("heading", { name: "Activity" })
  session.active = false
  void client.invalidateQueries({ queryKey: ["ui"] })
  returnToTab()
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
