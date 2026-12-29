import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { ConnectionsScreen } from "@/components/connections"
import { GroupChooser, ManageGroups } from "@/components/groups"
import { GroupContext, groupKey, type GroupResponse } from "@/lib/groups"

vi.mock("@tanstack/react-router", () => ({ useRouter: () => ({}), useNavigate: () => vi.fn(), useSearch: () => ({}) }))

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const noUses = { requests: false, playback: false, refreshes: false, recentlyAdded: false, paused: false }
function fixture(): GroupResponse {
  const common = { recentlyAdded: false, discord: false, anchor: false, mapping: false }
  const off = { state: "off", options: {}, connections: {} } as const
  return {
    setupPending: false,
    version: "first",
    kinds: {},
    settings: {
      groups: {
        requests: {
          enabled: false,
          options: { ...common, discover: false, availability: false, household: false, tags: false, rules: false },
        },
        playback: { enabled: false, options: { ...common, recording: true, tautulli: false } },
        refreshes: {
          enabled: true,
          options: { ...common, confirmation: false, retries: false, comparison: false, reportOnly: false },
        },
      },
      sources: {
        tmdbApi: false,
        tmdbImages: false,
        tvdbImages: false,
        musicBrainz: false,
        fanart: false,
        coverArtArchive: false,
        remotePosters: false,
      },
      connections: {},
    },
    resolved: {
      groups: { requests: off, playback: off, refreshes: { ...off, state: "needsSetup" } },
      sources: {},
      recentlyAdded: {},
      videoDiscovery: false,
      albumDiscovery: false,
      albumConfirmation: false,
    },
  }
}

function show(data: GroupResponse, children: React.ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  function view(value: GroupResponse) {
    client.setQueryData(groupKey, value)
    return (
      <QueryClientProvider client={client}>
        <GroupContext.Provider value={value}>{children}</GroupContext.Provider>
      </QueryClientProvider>
    )
  }
  const result = render(view(data))
  return (value: GroupResponse) => result.rerender(view(value))
}
function checkbox(name: string) {
  return screen.getByRole("checkbox", { name })
}
function click(name: string) {
  fireEvent.click(screen.getByRole("button", { name }))
}

test("Requests alone defaults to Discover only during setup and remembers a manual opt-out", async () => {
  const data = fixture()
  data.setupPending = true
  const writes: unknown[] = []
  vi.stubGlobal("fetch", async (_url: string, init: RequestInit) => {
    writes.push(JSON.parse(String(init.body)))
    return new Response(null, { status: 409 })
  })
  const update = show(data, <GroupChooser />)
  expect(checkbox("Refreshes")).toHaveProperty("checked", true)
  fireEvent.click(checkbox("Requests"))
  fireEvent.click(checkbox("Refreshes"))
  expect(checkbox("Discover")).toHaveProperty("checked", true)
  fireEvent.click(checkbox("Discover"))
  fireEvent.click(checkbox("Playback"))
  fireEvent.click(checkbox("Playback"))
  update({ ...data, version: "second" })
  click("Continue")
  expect(await screen.findByRole("alert")).toBeTruthy()
  const expected = fixture().settings
  expected.groups.requests.enabled = true
  expected.groups.refreshes.enabled = false
  expect(writes).toEqual([{ settings: expected, version: "first" }])
})

test("Recently added can stop for one group or everywhere, without erasing server choices or enabling other sources", async () => {
  const data = fixture()
  const { groups } = data.settings
  groups.requests.enabled = true
  for (const group of Object.values(groups)) group.options.recentlyAdded = true
  data.settings.connections.server = { ...noUses, recentlyAdded: true }
  const writes: unknown[] = []
  vi.stubGlobal("fetch", async (_url: string, init: RequestInit) => {
    writes.push(JSON.parse(String(init.body)))
    return Response.json(data)
  })
  show(data, <ManageGroups />)
  click("Manage groups")
  fireEvent.click(checkbox("Recently added for Requests"))
  expect(checkbox("Recently added for Refreshes")).toHaveProperty("checked", true)
  fireEvent.click(checkbox("TMDB images"))
  click("Save changes")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  const expected = structuredClone(data.settings)
  expected.groups.requests.options.recentlyAdded = false
  expected.sources.tmdbImages = true
  expect(writes[0]).toEqual({ settings: expected, version: "first" })
  click("Manage groups")
  click("Turn off Recently added everywhere")
  click("Save changes")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  const allOff = structuredClone(data.settings)
  for (const group of Object.values(allOff.groups)) group.options.recentlyAdded = false
  expect(writes[1]).toEqual({ settings: allOff, version: "first" })
})

test("a new Arr saves only confirmed uses in its first write, then reloads settings", async () => {
  const data = fixture()
  data.settings.groups.requests.enabled = true
  const calls: string[] = []
  const writes: unknown[] = []
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    calls.push(`${init.method ?? "GET"} ${url}`)
    if (init.body) writes.push(JSON.parse(String(init.body)))
    return Response.json(url === "/api/groups" ? data : [])
  })
  show(data, <ConnectionsScreen />)
  click("Add connection")
  fireEvent.change(screen.getByLabelText("Kind"), { target: { value: "radarr" } })
  expect(screen.queryByRole("checkbox", { name: "Playback" })).toBeNull()
  expect(checkbox("Requests")).toHaveProperty("checked", true)
  fireEvent.click(checkbox("Refreshes"))
  for (const [label, value] of [
    ["Name", "Movies"],
    ["URL", "https://movies.example"],
    ["API key", "test"],
  ])
    fireEvent.change(screen.getByLabelText(label), { target: { value } })
  click("Save connection")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(writes).toEqual([expect.objectContaining({ groupVersion: "first", uses: { ...noUses, requests: true } })])
  expect(calls.slice(calls.indexOf("POST /api/connections"), calls.indexOf("POST /api/connections") + 2)).toEqual([
    "POST /api/connections",
    "GET /api/groups",
  ])
})

test("paused sources stay editable and testable without loading request defaults or Tautulli progress", async () => {
  const data = fixture()
  data.settings.groups.requests.enabled = true
  data.settings.groups.playback.enabled = true
  data.settings.groups.playback.options.tautulli = true
  data.kinds = { movies: "radarr", history: "tautulli" }
  data.settings.connections.movies = { ...noUses, requests: true, paused: true }
  data.settings.connections.history = { ...noUses, playback: true, paused: true }
  data.resolved.groups.requests = { state: "ready", connections: { other: true }, options: {} }
  data.resolved.groups.playback = { state: "ready", connections: { plex: true }, options: { tautulli: "ready" } }
  const rows = Object.entries(data.kinds).map(([id, kind]) => ({
    id,
    kind,
    name: id,
    url: "https://example.com",
    profileId: "",
    webhookURL: "",
    webhookCredentialsSet: false,
    pathMapping: { from: "", to: "" },
    libraries: [],
    selectedLibraries: [],
  }))
  const calls: string[] = []
  const writes: unknown[] = []
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    calls.push(url)
    if (init.body) writes.push(JSON.parse(String(init.body)))
    return Response.json(url === "/api/groups" ? data : rows)
  })
  show(data, <ConnectionsScreen />)
  fireEvent.click(await screen.findByRole("button", { name: "Edit movies" }))
  expect(screen.getByRole("button", { name: "Test history" })).toBeTruthy()
  expect(checkbox("Pause")).toHaveProperty("checked", true)
  fireEvent.click(checkbox("Pause"))
  click("Save connection")
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(writes).toEqual([expect.objectContaining({ uses: { ...noUses, requests: true }, groupVersion: "first" })])
  expect(calls.filter(path => path.startsWith("/api/watch") || path.startsWith("/api/requests"))).toEqual([])
})

test("an off selection is not evidence of missing configuration", () => {
  const data = fixture()
  data.resolved.sources = { tmdbApi: "off", fanart: "needsSetup" }
  data.settings.sources.fanart = true
  show(data, <ManageGroups />)
  click("Manage groups")
  fireEvent.click(checkbox("Requests"))
  fireEvent.click(checkbox("TMDB API"))
  expect(screen.queryByText(/Choose Requests on a Radarr/)).toBeNull()
  expect(screen.getAllByText("Requires a configured API key.")).toHaveLength(1)
  expect(checkbox("Fanart.tv").getAttribute("aria-describedby")).toBeTruthy()
  expect(checkbox("TMDB API").getAttribute("aria-describedby")).toBeNull()
})
