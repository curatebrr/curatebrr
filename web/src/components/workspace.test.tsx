import { connectionRegistry } from "@/lib/connections"
import { applySources, outsideSources } from "@/lib/outside-sources"
import { ownerGroups, radarr } from "@/test/groups"
import { GroupContext } from "@/lib/groups"
import { watchSessionChanges } from "@/lib/auth"
import { serverOptions } from "@/lib/ui-api"
import { AppLogo } from "@/components/app-logo"
import { Settings } from "@/components/request-defaults"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { createMemoryHistory, RouterContextProvider, RouterProvider } from "@tanstack/react-router"
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { createAppRouter } from "@/router"
import { requestOptions, type RequestOptions } from "@/lib/requests"

afterEach(() => vi.unstubAllGlobals())

test("app logos omit unsupported kinds and label a standalone badge", () => {
  const { rerender } = render(<AppLogo kind="discord" label="Logo" />)
  expect(screen.queryByRole("img")).toBeNull()
  rerender(<AppLogo label="Logo" />)
  expect(screen.queryByRole("img")).toBeNull()
  rerender(<AppLogo kind="toString" label="Logo" />)
  expect(screen.queryByRole("img")).toBeNull()
  rerender(<AppLogo kind="sonarr" label="In TV upstairs" />)
  expect(screen.getByRole("img", { name: "In TV upstairs" }).getAttribute("src")).toBe("/sonarr.svg")
})

const activity = {
  items: [
    {
      id: "title/one",
      title: "Arrival",
      detail: "2016 · Upgrade",
      arr: "Radarr",
      sourceKind: "radarr",
      serverId: "silo",
      server: "Silo",
      state: "Held",
      occurredAt: "2026-11-05T10:20:00Z",
      note: "Waiting for recovery",
      titleRef: { kind: "movie", tmdbId: 329865 },
    },
  ],
  summary: { confirmedToday: 0, awaitingConfirmation: 0, held: 1, mismatches: 0 },
  arrs: ["Radarr"],
  servers: [{ id: "silo", name: "Silo" }],
}
const workspaceGroups = ownerGroups({
  "radarr/one": "radarr",
  "lidarr/one": "lidarr",
  archive: "lidarr",
  waiting: "silo",
  empty: "silo",
})
const browserSources = ["selected", ...[...Object.keys(workspaceGroups.resolved.sources), "library"].sort()].join(",")
function serve(extra: (path: string, init?: RequestInit) => unknown = () => undefined, start = "/activity") {
  applySources(browserSources)
  const requests: { path: string; method: string; body: unknown }[] = []
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input)
      requests.push({ path, method: init?.method || "GET", body: init?.body ? JSON.parse(String(init.body)) : null })
      const scoped = path.startsWith("/api/requests?identity=")
      const result =
        (await extra(scoped ? "/api/requests" : path, init)) ?? (path === "/api/requests/approvals" ? [] : undefined)
      if (path === "/api/groups" && result === undefined)
        return Response.json(workspaceGroups, { headers: { "Curatebrr-Sources": browserSources } })
      if (result instanceof Response) return result
      if (scoped && Array.isArray(result)) {
        const identity = new URLSearchParams(path.split("?")[1]).get("identity")
        return Response.json(
          result.filter(
            row =>
              identity === `tmdb:${row.tmdbId}` ||
              identity === `tvdb:${row.tvdbId}` ||
              identity === `artist:${row.artistMbid?.toLowerCase()}`
          )
        )
      }
      const data =
        result !== undefined
          ? result
          : path === "/auth/status"
            ? {
                setupRequired: false,
                authenticated: true,
                groups: workspaceGroups,
              }
            : path === "/api/auth/me"
              ? { username: "owner" }
              : path.startsWith("/api/ui/activity?")
                ? activity
                : path === "/api/servers"
                  ? { items: [] }
                  : path === "/api/mismatches"
                    ? { items: [], lastCompare: null, unanswered: [] }
                    : path === "/api/streams"
                      ? { items: [], servers: [], count: 0 }
                      : undefined
      if (data === undefined) throw new Error(`Unexpected request ${path}`)
      return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } })
    })
  )
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const router = createAppRouter(createMemoryHistory({ initialEntries: [start] }), queryClient)
  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return { requests, router, queryClient }
}

test("More highlights secondary screens and returns focus when Escape closes navigation", async () => {
  const { router } = serve()
  router.history.push("/mismatches")
  await router.load()
  await screen.findByRole("heading", { name: "Mismatches" })
  const more = within(screen.getByRole("navigation", { name: "Primary" })).getByRole("button", { name: "More" })
  expect(more.getAttribute("aria-current")).toBe("page")
  fireEvent.click(more)
  expect(await screen.findByRole("dialog", { name: "Navigation" })).toBeTruthy()
  expect(more.getAttribute("aria-expanded")).toBe("true")
  fireEvent.keyDown(document, { key: "Escape" })
  expect(screen.queryByRole("dialog", { name: "Navigation" })).toBeNull()
  expect(more.getAttribute("aria-expanded")).toBe("false")
  expect(document.activeElement).toBe(more)
})

test("a drawer link returns focus to More on the destination screen", async () => {
  serve()
  fireEvent.click(await screen.findByRole("button", { name: "More" }))
  const drawer = await screen.findByRole("dialog", { name: "Navigation" })
  fireEvent.click(within(drawer).getByRole("link", { name: "Mismatches" }))
  await screen.findByRole("heading", { name: "Mismatches" })
  await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("button", { name: "More" })))
})

test("Activity filters request server state, links each title to its page and opens a title event log", async () => {
  const { requests } = serve(path =>
    path === "/api/activity/title%2Fone/events"
      ? {
          title: "Arrival",
          detail: "Radarr · Silo",
          events: [
            {
              id: "event",
              occurredAt: "2026-11-05T10:20:00Z",
              server: "Silo",
              state: "Held",
              detail: "Storage unavailable",
            },
          ],
        }
      : undefined
  )
  await screen.findByRole("heading", { name: "Activity" })
  expect((await screen.findByRole("link", { name: "Held refreshes 1" })).getAttribute("href")).toBe("/servers")
  expect(screen.getByRole("link", { name: "Open mismatches 0" }).getAttribute("href")).toBe("/mismatches")
  expect(document.title).toBe("Activity · curatebrr")
  expect(screen.getByRole("link", { name: "Skip to content" }).getAttribute("href")).toBe("/activity#content")
  fireEvent.change(await screen.findByLabelText("State"), { target: { value: "Held" } })
  await waitFor(() => expect(requests.some(request => request.path.includes("state=Held"))).toBe(true))
  expect((await screen.findByRole("link", { name: "Arrival" })).getAttribute("href")).toBe("/movie/329865")
  fireEvent.click(await screen.findByRole("button", { name: "Event log for Arrival" }))
  expect(await screen.findByRole("dialog", { name: "Event log" })).toBeTruthy()
  expect(await screen.findByText("Storage unavailable")).toBeTruthy()
})

test("a renamed Lidarr source still opens its refresh receipt without implying a file confirmation", async () => {
  serve(path =>
    path.startsWith("/api/ui/activity?")
      ? {
          ...activity,
          items: [
            {
              id: "music/one",
              title: "Random Access Memories",
              detail: "Upgrade",
              arr: "Music imports",
              sourceKind: "lidarr",
              serverId: "plex",
              server: "Plex Music",
              state: "Sent",
              occurredAt: "2026-11-05T10:20:00Z",
              note: "Targeted album refresh sent.",
            },
          ],
          arrs: ["Music imports"],
          servers: [{ id: "plex", name: "Plex Music" }],
        }
      : path === "/api/activity/music%2Fone/events"
        ? {
            title: "Random Access Memories",
            detail: "Music imports · Plex Music",
            events: [
              {
                id: "receipt",
                occurredAt: "2026-11-05T10:20:00Z",
                server: "Plex Music",
                state: "Sent",
                detail: "Refresh accepted.",
              },
            ],
          }
        : undefined
  )
  fireEvent.click(await screen.findByRole("button", { name: "Refresh receipt for Random Access Memories" }))
  const receipt = within(await screen.findByRole("dialog", { name: "Refresh receipt" }))
  expect(await receipt.findByText(/^Lidarr reports the import through its webhook\./)).toBeTruthy()
  expect(screen.getByText("Music imports · Webhook")).toBeTruthy()
})

test("mismatches name every list that came back without files", async () => {
  let unanswered = [
    { connectionId: "silo", name: "Silo", kind: "silo", library: "Movies" },
    { connectionId: "plex", name: "Plex", kind: "plex", library: "" },
    { connectionId: "radarr", name: "Radarr", kind: "radarr" },
  ]
  const { router, queryClient } = serve(path =>
    path === "/api/mismatches" ? { items: [], lastCompare: "2026-12-30T10:00:00Z", unanswered } : undefined
  )
  router.history.push("/mismatches")
  await router.load()
  const notice = await screen.findByText(
    "Movies on Silo, Unnamed library on Plex, and Radarr listed no files at the last check."
  )
  expect(notice.closest("[role=status]")?.textContent).toContain("queued no refreshes")
  unanswered = []
  await queryClient.invalidateQueries()
  await waitFor(() => expect(screen.queryByText(/listed no files/)).toBeNull())
  expect(screen.getByText("No open mismatches.")).toBeTruthy()
})

test("mismatches refresh one title and Check now requests a compare", async () => {
  const { requests, router } = serve(path =>
    path === "/api/mismatches"
      ? {
          items: [
            {
              id: "mismatch/one",
              activityId: "title/one",
              title: "Arrival",
              detail: "2016 · Upgrade",
              arr: "Movies 4K",
              sourceKind: "radarr",
              server: "Silo",
              serverKind: "silo",
              expected: [{ path: "/movies/Arrival/new.mkv", size: 2000 }],
              actual: [{ path: "/movies/Arrival/old.mkv", size: 1000 }],
              since: "2026-11-05T10:00:00Z",
              notified: null,
            },
          ],
          lastCompare: null,
          unanswered: [],
        }
      : ["/api/mismatches/mismatch%2Fone/refresh", "/api/compare"].includes(path)
        ? {}
        : undefined
  )
  router.history.push("/mismatches")
  await router.load()
  const difference = (await screen.findByText("Path and size differ")).closest("details")
  if (!difference) throw new Error("Missing movie comparison")
  expect(difference.querySelector(".file-line p")?.textContent).toBe("/movies/Arrival/new.mkv")
  expect(difference.querySelectorAll(".file-line p")[1]?.textContent).toBe("/movies/Arrival/old.mkv")
  expect(within(difference).getByText("Silo is 1,000 bytes smaller")).toBeTruthy()
  expect(screen.getByRole("link", { name: "Mismatches, 1 open" })).toBeTruthy()
  expect(screen.getByText("Expected from Movies 4K")).toBeTruthy()
  expect(screen.getByText("What Silo has")).toBeTruthy()
  expect(screen.getAllByRole("presentation").map(logo => logo.getAttribute("src"))).toEqual([
    "/radarr.svg",
    "/radarr.svg",
    "/silo.png",
  ])
  expect(screen.queryByText("Discord notified")).toBeNull()
  fireEvent.click(screen.getByRole("button", { name: "Refresh now" }))
  const dialog = await screen.findByRole("dialog")
  fireEvent.click(within(dialog).getByRole("button", { name: "Refresh now" }))
  await waitFor(() =>
    expect(
      requests.some(request => request.path === "/api/mismatches/mismatch%2Fone/refresh" && request.method === "POST")
    ).toBe(true)
  )
  await waitFor(() => expect(screen.getByRole("button", { name: "Check now" })).toHaveProperty("disabled", false))
  fireEvent.click(screen.getByRole("button", { name: "Check now" }))
  await waitFor(() =>
    expect(requests.some(request => request.path === "/api/compare" && request.method === "POST")).toBe(true)
  )
})

const server = {
  id: "silo",
  name: "Silo",
  kind: "silo",
  url: "http://silo:8080",
  libraries: ["Movies"],
  healthy: true,
  anchor: { state: "Present", path: "/storage/marker" },
  heldCount: 3,
  readyCount: 2,
  lastPass: null,
  nextPass: null,
  confirmedCount: null,
  build: "",
  capabilities: { folderRefresh: null, filePathSize: null, observedAt: null },
  consecutiveFailures: 0,
}

test("library counts refresh after a connection edit keeps the same library names", async () => {
  let edited = false
  const { router, queryClient } = serve(path => {
    if (path === "/api/servers") return { items: [edited ? { ...server, url: "http://new:8080" } : server] }
    if (path === "/api/servers/silo/libraries") {
      return {
        countedAt: new Date().toISOString(),
        items: [{ id: edited ? "2" : "1", name: "Movies", counts: { movie: edited ? 99 : 7 } }],
      }
    }
  })
  router.history.push("/servers")
  await router.load()
  expect(await screen.findByRole("cell", { name: "7 movies" })).toBeTruthy()

  edited = true
  await queryClient.invalidateQueries({ queryKey: ["ui"] })
  expect(await screen.findByText("http://new:8080")).toBeTruthy()
  expect(await screen.findByRole("cell", { name: "99 movies" })).toBeTruthy()
})

function mockLiveUpdates() {
  const sources: FakeSource[] = []
  class FakeSource extends EventTarget {
    static CLOSED = 2
    readyState = 0
    onerror?: () => void
    onopen?: () => void
    onmessage?: () => void
    constructor() {
      super()
      sources.push(this)
    }
    close() {
      this.readyState = 2
    }
  }
  vi.stubGlobal("EventSource", FakeSource)
  return sources
}

test("a pre-subscription server response arriving after the greeting cannot re-enable send", async () => {
  const sources = mockLiveUpdates()
  let release: (() => void) | undefined
  let reads = 0
  const { router } = serve(path => {
    if (path.endsWith("/libraries")) return { countedAt: new Date().toISOString(), items: [] }
    if (path !== "/api/servers") return
    if (++reads > 1) return { items: [{ ...server, readyCount: 0 }] }
    return new Response(
      new ReadableStream({
        start(controller) {
          release = () => {
            controller.enqueue(new TextEncoder().encode(JSON.stringify({ items: [server] })))
            controller.close()
          }
        },
      })
    )
  })
  router.history.push("/servers")
  await router.load()
  await waitFor(() => expect(reads).toBe(1))
  const source = sources.at(-1)
  await act(async () => {
    source?.onopen?.()
    source?.onmessage?.()
  })
  await act(async () => release?.())
  const send = await screen.findByRole("button", { name: "Send held refreshes now" })
  await waitFor(() => expect(send).toHaveProperty("disabled", true))
  expect(reads).toBe(2)
})

test.each([false, true])("first connection updates cached Send eligibility after a failed refresh=%s", async failed => {
  const sources = mockLiveUpdates()
  let available = true
  let readyCount = 1
  const { router, queryClient } = serve(path => {
    if (path.endsWith("/libraries")) return { countedAt: new Date().toISOString(), items: [] }
    if (path === "/api/servers") {
      return available ? { items: [{ ...server, readyCount }] } : new Response(null, { status: 503 })
    }
  })
  router.history.push("/servers")
  await router.load()
  const send = await screen.findByRole("button", { name: "Send held refreshes now" })
  if (failed) {
    available = false
    await act(async () => queryClient.refetchQueries({ queryKey: serverOptions.queryKey, exact: true }))
    await screen.findByRole("button", { name: "Try again" })
    available = true
  }
  expect(send).toHaveProperty("disabled", false)
  readyCount = 0
  const source = sources.at(-1)
  await act(async () => {
    source?.onopen?.()
    source?.onmessage?.()
  })
  await waitFor(() => expect(send).toHaveProperty("disabled", true))
  expect(screen.queryByRole("button", { name: "Try again" })).toBeNull()
  expect(queryClient.getQueryData(serverOptions.queryKey)?.items[0].readyCount).toBe(0)
})

test("the live greeting leaves failed counts for Retry while changes and reconnects refresh them", async () => {
  const sources = mockLiveUpdates()
  const { router, requests } = serve(path => {
    if (path === "/api/servers") return { items: [server] }
    if (path === "/api/servers/silo/libraries") return new Response(null, { status: 502 })
  })
  router.history.push("/servers")
  await router.load()
  const retry = () => screen.findByRole("button", { name: "Retry" })
  const reads = () => requests.filter(r => r.path.endsWith("/libraries")).length
  await retry()
  const source = sources.at(-1)
  const serverReads = () => requests.filter(r => r.path === "/api/servers").length
  const before = serverReads()
  await act(async () => {
    source?.onopen?.()
    source?.onmessage?.()
  })
  expect(serverReads()).toBe(before + 1)
  expect(reads()).toBe(1)
  await act(async () => source?.onmessage?.())
  await retry()
  expect(reads()).toBe(2)
  await act(async () => {
    source?.onopen?.()
    source?.onmessage?.()
  })
  await retry()
  expect(reads()).toBe(3)
})

test("library cards show unknown and zero separately and retry only the failed server", async () => {
  let down = true
  const countedAt = new Date().toISOString()
  const { router, requests } = serve(path => {
    if (path === "/api/servers") return { items: [server, { ...server, id: "plex", name: "Plex", kind: "plex" }] }
    if (path === "/api/servers/silo/libraries") {
      return { countedAt, items: [{ id: "tv", name: "TV", counts: { series: 0, season: null, episode: 0 } }] }
    }
    if (path === "/api/servers/plex/libraries") {
      if (down) return new Response(null, { status: 502 })
      return { countedAt, items: [{ id: "movies", name: "Movies", counts: { movie: 1 } }] }
    }
  })
  router.history.push("/servers")
  await router.load()
  const retry = await screen.findByRole("button", { name: "Retry" })
  expect(await screen.findByRole("cell", { name: "0 · Unknown · 0" })).toBeTruthy()
  for (const attempt of [1, 2]) {
    fireEvent.click(retry)
    await screen.findByText(new RegExp(`still unavailable after ${attempt}`))
  }
  down = false
  fireEvent.click(retry)
  expect(await screen.findByRole("cell", { name: "1 movie" })).toBeTruthy()
  expect(requests.filter(r => r.path === "/api/servers/silo/libraries")).toHaveLength(1)
})

test("held work can be sent only for a healthy server", async () => {
  const { requests, router, queryClient } = serve(path =>
    path === "/api/servers"
      ? {
          items: [
            server,
            { ...server, id: "plex", name: "Plex", kind: "plex", healthy: false },
            { ...server, id: "waiting", name: "Waiting server", heldCount: 1, readyCount: 0 },
            { ...server, id: "empty", name: "Empty server", heldCount: 0, readyCount: 0 },
          ],
        }
      : path === "/api/servers/silo/send-held"
        ? {}
        : path.endsWith("/libraries")
          ? { countedAt: new Date().toISOString(), items: [] }
          : undefined
  )
  router.history.push("/servers")
  await router.load()
  const buttons = await screen.findAllByRole("button", { name: "Send held refreshes now" })
  expect(buttons).toHaveLength(3)
  expect(screen.getAllByText(/Check file path and size/)).toHaveLength(4)
  expect(buttons[1]).toHaveProperty("disabled", true)
  expect(buttons[2]).toHaveProperty("disabled", true)
  expect(screen.getByText(/^1 held folder is not ready to send yet\./)).toBeTruthy()
  expect(screen.getByRole("link", { name: "Media servers, 7 held" })).toBeTruthy()
  expect(screen.getByRole("button", { name: "More, needs attention" })).toBeTruthy()
  expect(screen.getAllByRole("link", { name: "Connection" })[0].getAttribute("href")).toBe("/connections?edit=silo")
  fireEvent.click(buttons[0])
  await waitFor(() =>
    expect(requests.some(request => request.path === "/api/servers/silo/send-held" && request.method === "POST")).toBe(
      true
    )
  )
  expect(requests.some(request => request.path === "/api/servers/plex/send-held")).toBe(false)
  act(() => queryClient.setQueryData(serverOptions.queryKey, { items: [] }))
  expect(await screen.findByRole("link", { name: "Media servers" })).toBeTruthy()
  expect(screen.getByRole("button", { name: "More" })).toBeTruthy()
})

test("a nav count that fails to load never reads as all clear", async () => {
  const { router } = serve(path =>
    path === "/api/mismatches" ? new Response(JSON.stringify({ error: "unavailable" }), { status: 503 }) : undefined
  )
  router.history.push("/activity")
  await router.load()
  expect(await screen.findByRole("link", { name: "Mismatches, status unavailable" })).toBeTruthy()
  expect(screen.getByRole("link", { name: "Media servers" })).toBeTruthy()
  expect(screen.getByRole("button", { name: "More, needs attention" })).toBeTruthy()
})

test("a failed sign-out from the phone drawer closes the drawer and shows the error", async () => {
  const { router } = serve(path => {
    if (path === "/api/auth/sign-out") throw new TypeError("network down")
    return undefined
  })
  router.history.push("/activity")
  await router.load()
  fireEvent.click(await screen.findByRole("button", { name: /^More/ }))
  const drawer = await screen.findByRole("dialog", { name: "Navigation" })
  fireEvent.click(within(drawer).getByRole("button", { name: "Sign out" }))
  expect(await screen.findByRole("alert")).toBeTruthy()
  expect(screen.queryByRole("dialog", { name: "Navigation" })).toBeNull()
})

test("refresh conflict displays the server's recovery message once in the open dialog", async () => {
  const { router } = serve(path =>
    path === "/api/mismatches"
      ? {
          items: [
            {
              id: "conflict",
              activityId: "title",
              title: "Arrival",
              detail: "Different file",
              arr: "Radarr",
              server: "Silo",
              serverKind: "silo",
              expected: [],
              actual: [],
              since: "2026-11-05T10:00:00Z",
              notified: null,
            },
          ],
          lastCompare: null,
          unanswered: [],
        }
      : path === "/api/mismatches/conflict/refresh"
        ? new Response(JSON.stringify({ error: "Mismatch changed. Reload before refreshing." }), {
            status: 409,
            headers: { "Content-Type": "application/json" },
          })
        : undefined
  )
  router.history.push("/mismatches")
  await router.load()
  fireEvent.click(await screen.findByRole("button", { name: "Refresh now" }))
  const dialog = await screen.findByRole("dialog")
  fireEvent.click(within(dialog).getByRole("button", { name: "Refresh now" }))
  const alerts = await screen.findAllByRole("alert")
  expect(alerts).toHaveLength(1)
  expect(within(dialog).getByRole("alert")).toBe(alerts[0])
  expect(alerts.every(alert => alert.textContent === "Mismatch changed. Reload before refreshing.")).toBe(true)
  fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }))
  expect(screen.getByRole("alert").textContent).toBe("Mismatch changed. Reload before refreshing.")
})

const savedConnection = {
  webhookURL: "",
  webhookCredentialsSet: false,
  id: "radarr/one",
  kind: "radarr",
  name: "Radarr",
  url: "http://radarr:7878",
  profileId: "",
  pathMapping: { from: "", to: "" },
  libraries: [],
  selectedLibraries: [],
}

test("a request list failure leaves search results visible and retries only saved statuses", async () => {
  let failed = true
  const { router, requests } = serve(path => {
    if (path === "/api/connections") return [savedConnection]
    if (path === "/api/requests") return failed ? new Response(null, { status: 503 }) : []
    if (path.startsWith("/api/requests/search?"))
      return [
        {
          id: 31,
          tmdbId: 17431,
          imdbId: "tt1182345",
          title: "Moon",
          titleSlug: "moon",
          year: 2009,
          overview: "",
          hasFile: false,
        },
      ]
  })
  router.history.push("/search?term=Moon")
  await router.load()
  const result = await screen.findByRole("link", { name: "View movie: Moon" })
  const notice = await screen.findByRole("alert")
  expect(notice.textContent).toContain("Saved request statuses")
  failed = false
  fireEvent.click(within(notice).getByRole("button", { name: "Retry" }))
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull())
  expect(result.isConnected).toBe(true)
  expect(requests.filter(r => r.path.startsWith("/api/requests/search?"))).toHaveLength(1)
  expect(requests.filter(r => r.path === "/api/requests")).toHaveLength(2)
})

test("managed movie title page links to its media servers and arr without a saved request", async () => {
  const movie = {
    id: 31,
    tmdbId: 17431,
    imdbId: "tt1182345",
    title: "Moon",
    titleSlug: "moon",
    year: 2009,
    overview: "",
    hasFile: true,
  }
  const { router, requests } = serve(path =>
    path === "/api/connections"
      ? [savedConnection]
      : path === "/api/requests"
        ? []
        : path.startsWith("/api/requests/search?")
          ? [movie]
          : path.startsWith("/api/requests/options?")
            ? { qualityProfiles: [], rootFolders: [], defaults: { qualityProfileId: 4, rootFolderPath: "/movies" } }
            : path.startsWith("/api/requests/title?")
              ? {
                  arrStatus: "imported",
                  arrUrl: "http://radarr:7878/movie/moon",
                  mediaServers: [
                    {
                      connectionId: "silo",
                      name: "Silo",
                      kind: "silo",
                      status: "mismatch",
                      inLibrary: true,
                      nativeUrl: "https://silo.example/item/current",
                    },
                    {
                      connectionId: "plex",
                      name: "Plex",
                      kind: "plex",
                      status: "matched",
                      nativeUrl: "https://plex.example/web/#!/server/current/details?key=current",
                    },
                  ],
                }
              : path.startsWith("/api/requests/details?")
                ? { status: "unavailable", reason: "TMDB application credential unavailable" }
                : undefined
  )
  router.history.push("/search")
  await router.load()
  expect(await screen.findByLabelText("Search titles")).toBeTruthy()
  expect(screen.queryByRole("combobox", { name: /connection/ })).toBeNull()
  fireEvent.change(await screen.findByLabelText("Search titles"), { target: { value: "Moon" } })
  await waitFor(() => expect(screen.getByRole("button", { name: "Search" })).toHaveProperty("disabled", false))
  fireEvent.click(screen.getByRole("button", { name: "Search" }))
  await screen.findByText("Open title to check libraries ›")
  expect(requests.filter(r => r.path.startsWith("/api/requests/title?"))).toHaveLength(0)
  fireEvent.click(await screen.findByRole("link", { name: "View movie: Moon" }))
  const page = await screen.findByRole("article", { name: "Moon" })
  expect(document.title).toBe("Moon · curatebrr")
  expect(router.state.location.pathname).toBe("/movie/17431")
  expect(within(page).getByText("In Radarr")).toBeTruthy()
  expect((await within(page).findByRole("link", { name: "Open Silo" })).getAttribute("href")).toBe(
    "https://silo.example/item/current"
  )
  expect(within(page).getByRole("link", { name: "Open Plex" }).getAttribute("href")).toContain("key=current")
  expect(within(page).getByRole("heading", { name: "Current status" })).toBeTruthy()
  expect(within(page).getAllByText("In library", { exact: true })).toHaveLength(1)
  expect(within(page).getByText("Mismatch", { exact: true })).toBeTruthy()
  expect(within(page).getByRole("link", { name: "Open Radarr" }).getAttribute("href")).toBe(
    "http://radarr:7878/movie/moon"
  )
  expect(within(page).getByRole("link", { name: "Open in IMDb" }).getAttribute("href")).toBe(
    "https://www.imdb.com/title/tt1182345/"
  )
  expect(within(page).queryByRole("link", { name: "Open in TMDB" })).toBeNull()
  expect(within(page).queryByRole("link", { name: "Open saved request" })).toBeNull()
  expect(within(page).getByRole("button", { name: "Request options" })).toBeTruthy()
  const titleReads = () => requests.filter(r => r.path.startsWith("/api/requests/title?"))
  const beforeBack = titleReads()
  expect(beforeBack.length).toBeGreaterThan(0)
  fireEvent.click(within(page).getByRole("button", { name: "Back" }))
  await screen.findByRole("link", { name: "View movie: Moon" })
  expect(router.state.location.search).toMatchObject({ term: "Moon" })
  expect(await screen.findByText("Previous library match · Silo · Plex")).toBeTruthy()
  expect(titleReads()).toEqual(beforeBack)
})

test("a managed movie links its arr before the arr poll records it", async () => {
  const movie = {
    id: 31,
    tmdbId: 17431,
    imdbId: "",
    title: "Moon",
    titleSlug: "moon-17431",
    year: 2009,
    overview: "",
    hasFile: true,
  }
  const { router } = serve(path =>
    path === "/api/connections"
      ? [savedConnection]
      : path === "/api/requests"
        ? []
        : path.startsWith("/api/requests/search?")
          ? [movie]
          : path.startsWith("/api/requests/title?")
            ? { mediaServers: [] }
            : path.startsWith("/api/requests/details?")
              ? { status: "unavailable", reason: "TMDB application credential unavailable" }
              : undefined
  )
  router.history.push("/search")
  await router.load()
  fireEvent.change(await screen.findByLabelText("Search titles"), { target: { value: "Moon" } })
  await waitFor(() => expect(screen.getByRole("button", { name: "Search" })).toHaveProperty("disabled", false))
  fireEvent.click(screen.getByRole("button", { name: "Search" }))
  fireEvent.click(await screen.findByRole("link", { name: "View movie: Moon" }))
  const page = await screen.findByRole("article", { name: "Moon" })
  expect(within(page).getByText("In Radarr")).toBeTruthy()
  expect((await within(page).findByRole("link", { name: "Open Radarr" })).getAttribute("href")).toBe(
    "http://radarr:7878/movie/moon-17431"
  )
})

test("a title held only by a media server still shows its library status", async () => {
  const { router } = serve(path =>
    path === "/api/connections"
      ? [savedConnection]
      : path === "/api/requests"
        ? []
        : path.startsWith("/api/requests/search?")
          ? [
              {
                id: 0,
                tmdbId: 17431,
                imdbId: "",
                title: "Moon",
                titleSlug: "moon",
                year: 2009,
                overview: "",
                hasFile: false,
              },
            ]
          : path.startsWith("/api/requests/title?")
            ? { mediaServers: [{ connectionId: "silo", name: "Silo", kind: "silo", status: "matched" }] }
            : path.startsWith("/api/requests/details?")
              ? { status: "unavailable", reason: "TMDB application credential unavailable" }
              : undefined
  )
  router.history.push("/movie/17431")
  await router.load()
  const page = await screen.findByRole("article", { name: "Moon" })
  expect(await within(page).findByText("In library", { exact: true })).toBeTruthy()
  expect(within(page).queryByText("In Radarr")).toBeNull()
})

test.each([
  { kind: "movie", id: 17431, available: true },
  { kind: "movie", id: 17431, available: false },
  { kind: "tv", id: 1234, available: true },
  { kind: "tv", id: 1234, available: false },
])("$kind title provider links with TMDB available=$available", async ({ kind, id, available }) => {
  const { router } = serve(path =>
    path === "/api/connections" || path === "/api/requests"
      ? []
      : path.startsWith("/api/requests/details?")
        ? available
          ? { status: "available", tmdbId: 77, imdbId: "tt0000077", title: "Signal lost", genres: [] }
          : { status: "unavailable", reason: "TMDB application credential unavailable" }
        : undefined
  )
  router.history.push(`/${kind}/${id}`)
  await router.load()
  await screen.findByRole("article", {
    name: available ? "Signal lost" : `${kind === "movie" ? "Movie · TMDB" : "TV · TVDB"} ${id}`,
  })
  if (!available) await screen.findByText("TMDB details unavailable.")
  const tvdb = screen.queryByRole("link", { name: "Open in TVDB" })
  if (kind === "tv") expect(tvdb?.getAttribute("href")).toBe("https://thetvdb.com/dereferrer/series/1234")
  else expect(tvdb).toBeNull()
  for (const [name, href] of [
    ["TMDB", `https://www.themoviedb.org/${kind}/77`],
    ["IMDb", "https://www.imdb.com/title/tt0000077/"],
  ]) {
    const link = screen.queryByRole("link", { name: `Open in ${name}` })
    if (available) {
      expect(link?.getAttribute("href")).toBe(href)
      expect(link?.getAttribute("target")).toBe("_blank")
      expect(link?.getAttribute("rel")).toBe("noreferrer")
    } else expect(link).toBeNull()
  }
  const notice = "This product uses the TMDB API but is not endorsed or certified by TMDB."
  expect(screen.getAllByText(notice)).toHaveLength(1)
  expect(within(screen.getByRole("contentinfo")).getByText(notice)).toBeTruthy()
  expect(screen.getAllByRole("img", { name: "TMDB" })).toHaveLength(1)
})

test("live events refresh a saved request's title page without repeating its title lookup or loading defaults", async () => {
  const events: { onmessage: (() => void) | null }[] = []
  vi.stubGlobal(
    "EventSource",
    class {
      onmessage: (() => void) | null = null
      constructor() {
        events.push(this)
      }
      addEventListener() {}
      close() {}
    }
  )
  const movie = {
    id: 1,
    tmdbId: 17431,
    imdbId: "",
    title: "Moon",
    titleSlug: "moon",
    year: 2009,
    overview: "",
    hasFile: false,
  }
  const record = {
    id: "saved",
    connectionId: savedConnection.id,
    ownerId: "owner",
    state: "accepted",
    problem: "",
    qualityProfileId: 4,
    rootFolderPath: "/movies",
    createdAt: "2026-11-14T00:00:00Z",
    updatedAt: "2026-11-14T00:00:00Z",
    tmdbId: movie.tmdbId,
    movie,
  }
  const { requests, router } = serve(path =>
    path === "/api/connections"
      ? [savedConnection]
      : path.startsWith("/api/requests/search?")
        ? [movie]
        : path.startsWith("/api/requests/options?")
          ? { qualityProfiles: [], rootFolders: [], defaults: { qualityProfileId: 4, rootFolderPath: "/movies" } }
          : path === "/api/requests"
            ? [record]
            : path === "/api/requests/saved"
              ? record
              : path.startsWith("/api/requests/title?")
                ? { mediaServers: [] }
                : path.startsWith("/api/requests/details?")
                  ? { status: "unavailable", reason: "TMDB application credential unavailable" }
                  : undefined
  )
  router.history.push("/movie/17431?requestId=saved")
  await router.load()
  await screen.findByRole("article", { name: "Moon" })
  const count = (prefix: string) => requests.filter(request => request.path.startsWith(prefix)).length
  const listReads = () => count("/api/requests?identity=tmdb%3A17431")
  await waitFor(() => expect(count("/api/requests/saved")).toBe(1))
  await waitFor(() => expect(count("/api/requests/options?")).toBe(1))
  const lookups = count("/api/requests/search?")
  const initialListReads = listReads()
  for (const expected of [2, 3]) {
    await act(async () => {
      events.at(-1)?.onmessage?.()
    })
    await waitFor(() => expect(count("/api/requests/saved")).toBe(expected))
    await waitFor(() => expect(listReads()).toBe(initialListReads + expected - 1))
    expect(count("/api/requests/search?")).toBe(lookups)
    expect(count("/api/requests/options?")).toBe(1)
  }
})

const popupMovie = {
  id: 0,
  tmdbId: 17431,
  imdbId: "",
  title: "Moon",
  titleSlug: "moon",
  year: 2009,
  overview: "A lunar story.",
  hasFile: false,
}
const popupSeries = {
  id: 0,
  tvdbId: 1234,
  title: "Signal lost",
  titleSlug: "signal-lost",
  seriesType: "standard",
  monitored: false,
  monitorNewItems: "none",
  qualityProfileId: 0,
  rootFolderPath: "",
  seasons: [0, 1, 2, 3].map(seasonNumber => ({
    seasonNumber,
    monitored: false,
    statistics: { episodeFileCount: 0, episodeCount: 10 },
  })),
}
const popupOptions = {
  qualityProfiles: [
    { id: 4, name: "HD" },
    { id: 7, name: "Anime" },
  ],
  rootFolders: [
    { id: 1, path: "/movies" },
    { id: 2, path: "/anime" },
  ],
  defaults: {
    qualityProfileId: 4,
    rootFolderPath: "/movies",
    anime: { qualityProfileId: 7, rootFolderPath: "/anime" },
  },
}
const popupPreview = {
  connectionId: savedConnection.id,
  reason: "Connection defaults",
  originalLanguage: "",
  managed: false,
  routeToken: "reviewed",
  qualityProfileId: 4,
  rootFolderPath: "/movies",
  options: popupOptions,
}
function servePopup(kind: "movie" | "tv" = "movie", options: RequestOptions = popupOptions, lookup?: unknown) {
  const record = {
    id: "popup-saved",
    ownerId: "owner",
    connectionId: savedConnection.id,
    state: "accepted",
    problem: "",
    qualityProfileId: 4,
    rootFolderPath: "/movies",
    createdAt: "2026-11-25T00:00:00Z",
    updatedAt: "2026-11-25T00:00:00Z",
    ...(kind === "movie"
      ? { tmdbId: 17431, movie: popupMovie }
      : {
          tvdbId: 1234,
          series: popupSeries,
          seasons: [1],
          allSeasons: false,
          progress: { total: 10, current: 0, downloading: 0 },
        }),
  }
  return serve((path, init) => {
    if (path === "/api/connections") return [{ ...savedConnection, kind: kind === "movie" ? "radarr" : "sonarr" }]
    if (path === "/api/requests") return init?.method === "POST" ? record : []
    if (path === "/api/requests/popup-saved") return record
    if (path.startsWith("/api/requests/search?")) return [lookup ?? (kind === "movie" ? popupMovie : popupSeries)]
    if (path === "/api/requests/preview") return { ...popupPreview, options }
    if (path.startsWith("/api/requests/details?")) return { status: "unavailable", reason: "No TMDB key" }
    if (path === "/api/discover")
      return {
        status: "available",
        rows: [
          {
            name: "Trending",
            status: "available",
            cards: [
              {
                kind: "movie",
                tmdbId: 17431,
                title: "Moon",
                overview: "A lunar story.",
                managedBy: [],
                targets: [{ connectionId: savedConnection.id }],
              },
            ],
          },
        ],
      }
  })
}

test("title Request opens a popup and keeps sole options as defaults without overrides", async () => {
  const { router, requests } = servePopup("movie", {
    qualityProfiles: [popupOptions.qualityProfiles[0]],
    rootFolders: [popupOptions.rootFolders[0]],
    defaults: { qualityProfileId: 0, rootFolderPath: "" },
  })
  router.history.push("/movie/17431")
  await router.load()
  const trigger = await screen.findByRole("button", { name: /^Request( options)?$/ })
  expect(screen.queryByRole("combobox", { name: "Quality profile" })).toBeNull()
  trigger.focus()
  fireEvent.click(trigger)
  const dialog = await screen.findByRole("dialog", { name: "Request Moon" })
  expect(await within(dialog).findByRole("combobox", { name: "Quality profile" })).toHaveProperty("value", "4")
  expect(within(dialog).getByRole("combobox", { name: "Root folder" })).toHaveProperty("value", "/movies")
  expect(within(dialog).getByRole("option", { name: "HD (default)" })).toHaveProperty("selected", true)
  fireEvent.click(within(dialog).getByRole("button", { name: "Request movie" }))
  await within(dialog).findByRole("link", { name: "Open saved request" })
  expect(requests.find(request => request.path === "/api/requests" && request.method === "POST")?.body).toEqual({
    connectionId: savedConnection.id,
    tmdbId: 17431,
    routeToken: "reviewed",
  })
  expect(screen.getByRole("dialog")).toBe(dialog)
  fireEvent.keyDown(document, { key: "Escape" })
  expect(screen.queryByRole("dialog")).toBeNull()
  expect(document.activeElement).toBe(trigger)
})

test.each([false, true])(
  "All seasons switch toggles every regular season and submits scope, exclude one=%s",
  async exclude => {
    const { router, requests } = servePopup("tv")
    router.history.push("/tv/1234")
    await router.load()
    fireEvent.click(await screen.findByRole("button", { name: /^Request( options)?$/ }))
    await screen.findByRole("button", { name: "Request missing episodes" })
    const all = await screen.findByRole("switch", { name: "All seasons" })
    const toggle = (name: string) => screen.getByRole("switch", { name })
    const button = (name: string) => screen.getByRole("button", { name })
    expect(all.getAttribute("aria-checked")).toBe("false")
    expect(button("Request missing episodes")).toHaveProperty("disabled", true)
    fireEvent.click(all)
    for (const number of [1, 2, 3]) expect(toggle(`Season ${number}`).getAttribute("aria-checked")).toBe("true")
    expect(toggle("Specials").getAttribute("aria-checked")).toBe("false")
    fireEvent.click(all)
    for (const number of [1, 2, 3]) expect(toggle(`Season ${number}`).getAttribute("aria-checked")).toBe("false")
    fireEvent.click(all)
    if (exclude) {
      fireEvent.click(toggle("Season 2"))
      expect(all.getAttribute("aria-checked")).toBe("false")
      expect(toggle("Season 1").getAttribute("aria-checked")).toBe("true")
      expect(toggle("Season 2").getAttribute("aria-checked")).toBe("false")
      expect(toggle("Season 3").getAttribute("aria-checked")).toBe("true")
    }
    fireEvent.click(button("Request missing episodes"))
    await waitFor(() =>
      expect(
        requests.find(request => request.path === "/api/requests" && request.method === "POST")?.body
      ).toMatchObject({
        tvdbId: 1234,
        allSeasons: !exclude,
        seasons: exclude ? [1, 3] : [],
      })
    )
  }
)

test.each([
  { name: "Specials under All", firstSpecials: false, exclude: false, specials: true },
  { name: "Specials before All", firstSpecials: true, exclude: false, specials: true },
  { name: "finite selection keeps Specials", firstSpecials: false, exclude: true, specials: true },
  { name: "Specials toggled off under All", firstSpecials: false, exclude: false, specials: false },
])("$name submits the selected scope", async ({ firstSpecials, exclude, specials }) => {
  const { router, requests } = servePopup("tv")
  router.history.push("/tv/1234")
  await router.load()
  fireEvent.click(await screen.findByRole("button", { name: /^Request( options)?$/ }))
  const all = await screen.findByRole("switch", { name: "All seasons" })
  await screen.findByRole("button", { name: "Request missing episodes" })
  const special = screen.getByRole("switch", { name: "Specials" })
  if (firstSpecials) fireEvent.click(special)
  fireEvent.click(all)
  if (!firstSpecials) fireEvent.click(special)
  expect(all.getAttribute("aria-checked")).toBe("true")
  expect(special.getAttribute("aria-checked")).toBe("true")
  expect(screen.getByText(/All current and future seasons are monitored, including Specials/)).toBeTruthy()
  if (!specials) fireEvent.click(special)
  if (exclude) fireEvent.click(screen.getByRole("switch", { name: "Season 2" }))
  expect(all.getAttribute("aria-checked")).toBe(String(!exclude))
  expect(special.getAttribute("aria-checked")).toBe(String(specials))
  fireEvent.click(screen.getByRole("button", { name: "Request missing episodes" }))
  await waitFor(() =>
    expect(requests.find(request => request.path === "/api/requests" && request.method === "POST")?.body).toMatchObject(
      {
        allSeasons: !exclude,
        seasons: exclude ? [0, 1, 3] : specials ? [0] : [],
      }
    )
  )
})

test("the request popup shows when the arr already has the title", async () => {
  const { router } = servePopup("movie", popupOptions, { ...popupMovie, id: 9, hasFile: true })
  router.history.push("/movie/17431")
  await router.load()
  fireEvent.click(await screen.findByRole("button", { name: /^Request( options)?$/ }))
  const dialog = await screen.findByRole("dialog", { name: "Request Moon" })
  expect(await within(dialog).findByText(`In ${savedConnection.name}`)).toBeTruthy()
})

test("only a monitored season with every counted episode on disk reads Available", async () => {
  const seasons = [
    { seasonNumber: 1, monitored: true, statistics: { episodeFileCount: 10, episodeCount: 10 } },
    { seasonNumber: 2, monitored: false, statistics: { episodeFileCount: 3, episodeCount: 3 } },
  ]
  const { router } = servePopup("tv", popupOptions, { ...popupSeries, seasons })
  router.history.push("/tv/1234")
  await router.load()
  fireEvent.click(await screen.findByRole("button", { name: /^Request( options)?$/ }))
  const dialog = await screen.findByRole("dialog", { name: "Request Signal lost" })
  const row = (name: string) => within(dialog).getByRole("switch", { name }).closest("tr") as HTMLElement
  await within(dialog).findByRole("switch", { name: "Season 2" })
  expect(within(row("Season 1")).getByText("Available")).toBeTruthy()
  expect(within(row("Season 2")).getByText("Partial")).toBeTruthy()
})

test("Discover Request uses prefilled defaults over Discover and its poster still navigates", async () => {
  const { router, requests } = servePopup()
  router.history.push("/discover")
  await router.load()
  const trigger = await screen.findByRole("button", { name: /^Request( options)?$/ })
  trigger.focus()
  fireEvent.click(trigger)
  const dialog = await screen.findByRole("dialog", { name: "Request Moon" })
  expect(await within(dialog).findByRole("combobox", { name: "Quality profile" })).toHaveProperty("value", "4")
  expect(router.state.location.pathname).toBe("/discover")
  fireEvent.click(within(dialog).getByRole("button", { name: "Request movie" }))
  await within(dialog).findByRole("link", { name: "Open saved request" })
  expect(requests.find(request => request.path === "/api/requests" && request.method === "POST")?.body).toEqual({
    connectionId: savedConnection.id,
    tmdbId: 17431,
    routeToken: "reviewed",
  })
  expect(router.state.location.pathname).toBe("/discover")
  await within(dialog).findByRole("button", { name: "Request accepted" })
  fireEvent.keyDown(document, { key: "Escape" })
  expect(document.activeElement).toBe(trigger)
  fireEvent.click(screen.getByRole("link", { name: "View movie: Moon" }))
  await screen.findByRole("article", { name: "Moon" })
  expect(router.state.location.pathname).toBe("/movie/17431")
})

const musicSource = { ...savedConnection, kind: "lidarr", id: "lidarr", name: "Music" }
const musicDestination = { ...musicSource, id: "archive", name: "Music archive" }
const musicPreview = {
  ...popupPreview,
  connectionId: musicSource.id,
  rootFolderPath: "/music",
  options: {
    qualityProfiles: [
      { id: 4, name: "Studio" },
      { id: 6, name: "Portable" },
    ],
    rootFolders: [{ id: 1, path: "/music" }],
    defaults: { qualityProfileId: 4, rootFolderPath: "/music" },
  },
}
function upcomingAlbums(monitored: boolean) {
  return {
    status: "available",
    rows: [
      {
        name: "Upcoming albums",
        status: "available",
        cards: [],
        albums: [
          {
            id: 7,
            connectionId: musicSource.id,
            title: "Upcoming album",
            releaseDate: "2026-12-01",
            artist: { id: 7, foreignArtistId: "artist-id", artistName: "Known artist", monitored },
          },
        ],
      },
    ],
  }
}

test.each([
  { body: "Bad Gateway", expected: "Artist monitoring failed" },
  { body: JSON.stringify({ error: "Lidarr unavailable" }), expected: "Lidarr unavailable" },
  { body: JSON.stringify({ problem: "Lidarr refused the artist" }), expected: "Lidarr refused the artist" },
])("Upcoming album monitoring handles an upstream failure: $expected", async ({ body, expected }) => {
  const { router } = serve(path => {
    if (path === "/api/connections") return [musicSource]
    if (path === "/api/requests/preview") return { ...musicPreview, managed: true }
    if (path === "/api/requests") return new Response(body, { status: 502 })
    if (path === "/api/discover") return upcomingAlbums(false)
  })
  router.history.push("/discover")
  await router.load()
  fireEvent.click(await screen.findByRole("button", { name: "Monitor artist" }))
  const dialog = within(await screen.findByRole("dialog", { name: "Monitor Known artist" }))
  fireEvent.click(await dialog.findByRole("button", { name: "Monitor artist" }))
  expect(await dialog.findByRole("alert")).toHaveProperty("textContent", expected)
})

test("an already monitored artist needs confirmation when only the explicit tags change", async () => {
  const tag = { id: 7, label: "studio" }
  const { requests, router } = serve((path, init) => {
    if (path === "/api/connections") return [musicSource]
    if (path === "/api/discover") return upcomingAlbums(true)
    if (path === "/api/requests/tags?connectionId=lidarr") return { arrGeneration: 2, tags: [tag] }
    if (path === "/api/requests/preview") {
      const { tags } = JSON.parse(String(init?.body))
      return { ...musicPreview, managed: true, arrGeneration: 2, tags }
    }
    if (path === "/api/requests") return Response.json({ error: "Lidarr unavailable" }, { status: 502 })
  })
  router.history.push("/discover")
  await router.load()
  fireEvent.click(await screen.findByRole("button", { name: "Monitor artist" }))
  const dialog = within(await screen.findByRole("dialog", { name: "Monitor Known artist" }))
  fireEvent.click(await dialog.findByRole("button", { name: "Choose tags" }))
  fireEvent.change(await dialog.findByLabelText("Add tag"), { target: { value: "7" } })
  const confirm = await dialog.findByRole("button", { name: "Confirm destination" })
  const submit = dialog.getByRole("button", { name: "Monitor artist" })
  expect(submit).toHaveProperty("disabled", true)
  fireEvent.click(confirm)
  expect(requests.some(request => request.path === "/api/requests")).toBe(false)
  fireEvent.click(submit)
  await dialog.findByRole("alert")
  expect(requests.find(request => request.path === "/api/requests")?.body).toEqual({
    connectionId: musicSource.id,
    artistMbid: "artist-id",
    routeToken: "reviewed",
    tags: [tag],
    tagGeneration: 2,
    tagConnectionId: musicSource.id,
  })
})

test("Upcoming albums routes a monitored artist by a custom choice and reconfirms after a stale preview", async () => {
  const choice = "Listening room"
  const identity = { connectionId: musicSource.id, artistMbid: "artist-id" }
  const record = {
    ...identity,
    id: "artist-request",
    connectionId: musicDestination.id,
    kind: "artist",
    ownerId: "owner",
    state: "waiting",
    problem: "",
    qualityProfileId: 4,
    rootFolderPath: "/music",
    createdAt: "2026-12-01T00:00:00Z",
    updatedAt: "2026-12-01T00:00:00Z",
  }
  const { requests, router } = serve((path, init) => {
    if (path === "/api/connections") return [savedConnection, musicSource, musicDestination]
    if (path === "/api/discover") return upcomingAlbums(true)
    if (path === "/api/requests/artist-request") return record
    const input = JSON.parse(String(init?.body ?? "null"))
    if (path === "/api/requests/preview")
      return {
        ...musicPreview,
        choices: [choice],
        managed: !input.choice,
        connectionId: input.choice ? musicDestination.id : musicSource.id,
        reason: input.live ? "Updated music rule" : "Music rule",
        routeToken: input.live ? "fresh" : "first",
      }
    if (path === "/api/requests")
      return input.routeToken === "fresh" ? record : Response.json({ error: "Destination changed" }, { status: 409 })
  })
  router.history.push("/discover")
  await router.load()
  const open = await screen.findByRole("button", { name: "Monitor artist" })
  const posts = (path: string) => requests.filter(r => r.method === "POST" && r.path === path).map(r => r.body)
  expect(posts("/api/requests/preview")).toEqual([])
  fireEvent.click(open)
  const dialog = within(await screen.findByRole("dialog", { name: "Monitor Known artist" }))
  const submit = () => dialog.getByRole("button", { name: "Monitor artist" })
  const choices = await dialog.findByRole("combobox", { name: "Request choice" })
  expect(
    within(choices)
      .getAllByRole("option")
      .map(option => option.textContent)
  ).toEqual(["Automatic", choice])
  expect(dialog.queryByRole("option", { name: savedConnection.name })).toBeNull()
  fireEvent.change(choices, { target: { value: choice } })
  const confirm = await dialog.findByRole("button", { name: "Confirm destination" })
  expect(dialog.getByRole("link", { name: "Change defaults" }).getAttribute("href")).toBe("/connections?edit=archive")
  expect(submit()).toHaveProperty("disabled", true)
  fireEvent.click(confirm)
  expect(posts("/api/requests")).toEqual([])
  fireEvent.click(submit())
  await dialog.findByText("Updated music rule")
  expect(posts("/api/requests/preview")).toEqual([
    identity,
    { ...identity, choice },
    { ...identity, choice, live: true },
  ])
  expect(submit()).toHaveProperty("disabled", true)
  fireEvent.click(dialog.getByRole("button", { name: "Confirm destination" }))
  expect(posts("/api/requests")).toEqual([{ ...identity, choice, routeToken: "first" }])
  fireEvent.click(submit())
  await dialog.findByRole("button", { name: "Waiting for Lidarr" })
  expect(posts("/api/requests")).toEqual([
    { ...identity, choice, routeToken: "first" },
    { ...identity, choice, routeToken: "fresh" },
  ])
})

test.each([
  {
    name: "a readable library",
    libraryStatus: { status: "In library", observedAlbums: 2, observedTracks: 12 },
    expected: "3 of 12 tracks",
    evidence: /^2 observed albums · 12 observed tracks/,
  },
  {
    name: "an unreadable library",
    libraryStatus: { status: "Unknown", observedTracks: 0 },
    expected: "3 tracks played",
    evidence: /^Observed albums and tracks unknown/,
  },
  {
    name: "a server that failed",
    libraryStatus: {
      status: "In library",
      observedTracks: 12,
      problem: "plex unreachable",
      servers: [{ connectionId: "plex", name: "Plex", status: "Unknown", problem: "plex unreachable", libraries: [] }],
    },
    expected: "3 tracks played",
    evidence: /^Observed albums and tracks unknown/,
  },
  {
    name: "a library that failed on a server that answered",
    libraryStatus: {
      status: "In library",
      observedAlbums: 2,
      observedTracks: 12,
      servers: [
        {
          connectionId: "plex",
          name: "Plex",
          status: "In library",
          observedTracks: 12,
          libraries: [
            { libraryId: "music", status: "In library", observedTracks: 12 },
            { libraryId: "more", status: "Unknown", problem: "library unreadable" },
          ],
        },
      ],
    },
    expected: "3 tracks played",
    evidence: /^Observed albums and tracks unknown/,
  },
  {
    name: "a second library without the artist",
    libraryStatus: {
      status: "In library",
      observedAlbums: 2,
      observedTracks: 12,
      servers: [
        {
          connectionId: "plex",
          name: "Plex",
          status: "In library",
          observedTracks: 12,
          libraries: [
            { libraryId: "music", status: "In library", observedTracks: 12 },
            { libraryId: "audiobooks", status: "Absent" },
          ],
        },
      ],
    },
    expected: "3 of 12 tracks",
    evidence: /^2 observed albums · 12 observed tracks/,
  },
  {
    name: "no tracks in the library",
    libraryStatus: { status: "Not in library", observedAlbums: 0, observedTracks: 0 },
    expected: "3 tracks played",
    evidence: /^0 observed albums · 0 observed tracks/,
  },
])("artist page counts tracks against $name", async ({ libraryStatus, expected, evidence }) => {
  const viewer = {
    key: "viewer:1",
    name: "Lu",
    servers: [{ kind: "plex", name: "Plex" }],
    plays: 4,
    completed: true,
    units: 3,
    latest: {
      viewerName: "Lu",
      title: "Opening",
      seasonNumber: null,
      episodeNumber: null,
      startedAt: "2026-12-03T18:00:00Z",
      endedAt: "2026-12-03T18:04:00Z",
      plays: 1,
      completed: true,
      positionSeconds: 240,
      durationSeconds: 240,
      source: "recorder",
    },
  }
  const { router } = serve(path => {
    if (path === "/api/connections") return [{ ...savedConnection, kind: "lidarr", name: "Lidarr" }]
    if (path === "/api/requests") return []
    if (path.startsWith("/api/requests/search?"))
      return {
        artists: [
          {
            id: 7,
            foreignArtistId: "artist-id",
            artistName: "Known artist",
            monitored: true,
            libraryStatus: { servers: [], ...libraryStatus },
          },
        ],
      }
    if (path === "/api/titles/artist/artist-id/watch")
      return { plays: 4, shortPlays: 0, lastPlayedAt: "2026-12-03T18:04:00Z", viewers: [viewer], units: [] }
    if (path === "/api/titles/artist/artist-id/refresh") return { rows: [], events: [] }
  })
  router.history.push("/artist/artist-id")
  await router.load()
  const played = await screen.findByRole("region", { name: "Played" })
  await waitFor(() =>
    expect(within(played).getByRole("rowheader", { name: /Lu/ }).closest("tr")?.textContent).toContain(expected)
  )
  if (expected === "3 tracks played") expect(within(played).getByText(/Track total unknown/)).toBeTruthy()
  const status = screen.getByRole("heading", { name: "Current status" }).closest("section") as HTMLElement
  expect(within(status).getByText(evidence)).toBeTruthy()
  expect(within(status).queryAllByText("plex unreachable").length).toBeLessThanOrEqual(1)
})

test.each([false, true])("artist page can monitor on a second Lidarr when monitored=%s", async monitored => {
  const { requests, router } = serve((path, init) => {
    if (path === "/api/connections") return [musicSource, musicDestination]
    if (path === "/api/requests")
      return init?.method === "POST" ? Response.json({ error: "Lidarr refused the artist" }, { status: 502 }) : []
    if (path.startsWith("/api/requests/search?"))
      return {
        artists: [{ id: monitored ? 7 : 0, foreignArtistId: "artist-id", artistName: "Blind Melon", monitored }],
      }
    if (path === "/api/requests/preview") {
      const input = JSON.parse(String(init?.body))
      return input.overrideConnectionId
        ? { ...musicPreview, connectionId: musicDestination.id, routeToken: "override" }
        : { ...musicPreview, managed: monitored, qualityProfileId: input.qualityProfileId ?? 4 }
    }
    if (path === "/api/titles/artist/artist-id/watch")
      return { plays: 0, shortPlays: 0, lastPlayedAt: null, viewers: [], units: [] }
    if (path === "/api/titles/artist/artist-id/refresh") return { rows: [], events: [] }
  })
  router.history.push("/search?term=Blind+Melon")
  await router.load()
  fireEvent.click(await screen.findByRole("link", { name: "View artist: Blind Melon" }))
  await screen.findByRole("heading", { level: 1, name: "Blind Melon" })
  expect(router.state.location.pathname).toBe("/artist/artist-id")
  expect(router.state.location.search).toEqual({ connectionId: musicSource.id })
  fireEvent.click(await screen.findByRole("button", { name: "Monitor artist" }))
  const dialog = within(await screen.findByRole("dialog", { name: "Monitor Blind Melon" }))
  const submit = await dialog.findByRole("button", { name: "Monitor artist" })
  expect(submit).toHaveProperty("disabled", false)
  expect(dialog.queryByRole("combobox", { name: "Request choice" })).toBeNull()
  if (monitored) {
    expect(dialog.queryByRole("combobox", { name: "Quality profile" })).toBeNull()
  } else {
    const profile = dialog.getByRole("combobox", { name: "Quality profile" })
    fireEvent.change(profile, { target: { value: "6" } })
    await waitFor(() => expect(profile).toHaveProperty("value", "6"))
  }
  fireEvent.change(dialog.getByRole("combobox", { name: "Lidarr connection" }), {
    target: { value: musicDestination.id },
  })
  const confirm = await dialog.findByRole("button", { name: "Confirm destination" })
  expect(dialog.getByRole("combobox", { name: "Quality profile" })).toHaveProperty("value", "4")
  expect(dialog.getByRole("combobox", { name: "Root folder" })).toHaveProperty("value", "/music")
  expect(submit).toHaveProperty("disabled", true)
  fireEvent.click(confirm)
  fireEvent.click(submit)
  await dialog.findByRole("alert")
  expect(requests.filter(r => r.method === "POST" && r.path === "/api/requests").map(r => r.body)).toEqual([
    {
      connectionId: musicSource.id,
      artistMbid: "artist-id",
      overrideConnectionId: musicDestination.id,
      routeToken: "override",
    },
  ])
})

test("Connections shows the latest poll failure and clears it after recovery", async () => {
  let health = { unhealthy: true, lastError: "arr request timed out" }
  const { router, queryClient } = serve(path =>
    path === "/api/connections" ? [{ ...savedConnection, health }] : undefined
  )
  router.history.push("/connections")
  await router.load()
  expect(await screen.findByText("Poll failed")).toBeTruthy()
  expect(screen.getByText("arr request timed out")).toBeTruthy()
  health = { unhealthy: false, lastError: "" }
  await queryClient.invalidateQueries({ queryKey: ["ui", "connections"] })
  expect(await screen.findByText("Poll healthy")).toBeTruthy()
  expect(screen.queryByText("arr request timed out")).toBeNull()
})

test("connection edits omit blank secrets, tests call the API and removal requires confirmation", async () => {
  const { requests, router } = serve((path, init) =>
    path === "/api/connections"
      ? [savedConnection]
      : path === "/api/connections/radarr%2Fone/test"
        ? { ok: true }
        : path === "/api/connections/radarr%2Fone"
          ? init?.method === "DELETE"
            ? {}
            : savedConnection
          : undefined
  )
  router.history.push("/connections")
  await router.load()
  fireEvent.click(await screen.findByRole("button", { name: "Edit Radarr" }))
  expect(screen.getByLabelText("API key")).toHaveProperty("value", "")
  fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Movies" } })
  fireEvent.click(screen.getByRole("button", { name: "Save connection" }))
  await waitFor(() => expect(requests.some(request => request.method === "PUT")).toBe(true))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  const update = requests.find(request => request.method === "PUT")
  expect(update?.body).toEqual({
    groupVersion: "saved",
    uses: { requests: true, refreshes: true, playback: false, paused: false, recentlyAdded: false },
    kind: "radarr",
    name: "Movies",
    url: "http://radarr:7878",
    profileId: "",
    pathMapping: { from: "", to: "" },
    selectedLibraries: [],
  })
  fireEvent.click(await screen.findByRole("button", { name: "Test Radarr" }))
  await waitFor(() =>
    expect(requests.some(request => request.path.endsWith("/test") && request.method === "POST")).toBe(true)
  )
  await waitFor(() => expect(screen.getByRole("button", { name: "Remove Radarr" })).toHaveProperty("disabled", false))
  fireEvent.click(screen.getByRole("button", { name: "Remove Radarr" }))
  expect(requests.some(request => request.method === "DELETE")).toBe(false)
  fireEvent.click(screen.getByRole("button", { name: "Remove connection" }))
  await waitFor(() => expect(requests.some(request => request.method === "DELETE")).toBe(true))
})

test("adding a media server lists real libraries and saves only the selected IDs", async () => {
  const { requests, router } = serve((path, init) =>
    path === "/api/connections"
      ? init?.method === "POST"
        ? { ...savedConnection, kind: "silo" }
        : []
      : path === "/api/connections/profiles"
        ? [{ id: "owner", name: "Owner" }]
        : path === "/api/connections/libraries"
          ? [
              { id: "movies", name: "Movies", paths: ["/server/library/Movies"] },
              { id: "tv", name: "TV Shows", paths: ["/server/library/TV"] },
            ]
          : undefined
  )
  router.history.push("/connections")
  await router.load()
  fireEvent.click(await screen.findByRole("button", { name: "Add connection" }))
  fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Silo" } })
  fireEvent.change(screen.getByLabelText("URL"), { target: { value: "http://silo:8080" } })
  fireEvent.change(screen.getByLabelText("Silo API key"), { target: { value: "secret" } })
  fireEvent.click(screen.getByRole("button", { name: "Load profiles" }))
  fireEvent.change(await screen.findByRole("combobox", { name: "Silo profile" }), { target: { value: "owner" } })
  await waitFor(() =>
    expect(screen.getByRole("button", { name: "Next: select libraries" }).matches(":disabled")).toBe(false)
  )
  fireEvent.click(screen.getByRole("button", { name: "Next: select libraries" }))
  fireEvent.click(await screen.findByRole("checkbox", { name: /Movies/ }))
  fireEvent.click(screen.getByRole("button", { name: "Save connection" }))
  await waitFor(() =>
    expect(requests.some(request => request.path === "/api/connections" && request.method === "POST")).toBe(true)
  )
  expect(
    requests.find(request => request.path === "/api/connections" && request.method === "POST")?.body
  ).toMatchObject({ selectedLibraries: ["movies"], credential: "secret", profileId: "owner" })
  expect(screen.queryByDisplayValue("secret")).toBeNull()
})

test("Plex authorization uses a PIN and a pending check never saves a connection", async () => {
  const { requests, router } = serve(path =>
    path === "/api/connections"
      ? []
      : path === "/api/connections/plex/pins"
        ? { id: 42, code: "pin-code", clientId: "client", authUrl: "https://app.plex.tv/auth#token" }
        : path === "/api/connections/libraries"
          ? new Response(JSON.stringify({ pending: true }), {
              status: 202,
              headers: { "Content-Type": "application/json" },
            })
          : undefined
  )
  router.history.push("/connections")
  await router.load()
  fireEvent.click(await screen.findByRole("button", { name: "Add connection" }))
  fireEvent.change(screen.getByLabelText("Kind"), { target: { value: "plex" } })
  fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Plex" } })
  fireEvent.change(screen.getByLabelText("URL"), { target: { value: "http://plex:32400" } })
  fireEvent.click(screen.getByRole("button", { name: "Connect with Plex" }))
  const authorization = await screen.findByRole("link", { name: "Authorize on Plex" })
  expect(authorization.getAttribute("href")).toBe("https://app.plex.tv/auth#token")
  await waitFor(() =>
    expect(screen.getByRole("button", { name: "Next: select libraries" }).matches(":disabled")).toBe(false)
  )
  fireEvent.click(screen.getByRole("button", { name: "Next: select libraries" }))
  expect(await screen.findByText(/Waiting for Plex authorization/)).toBeTruthy()
  expect(
    requests.filter(request => request.method === "POST").every(request => request.path !== "/api/connections")
  ).toBe(true)
  expect(requests.find(request => request.path === "/api/connections/libraries")?.body).toMatchObject({
    plexPin: { id: 42, code: "pin-code", clientId: "client" },
  })
})

const siloConnection = {
  ...savedConnection,
  id: "silo/one",
  kind: "silo",
  name: "Silo",
  url: "http://silo:8080",
  profileId: "old-profile",
}

test("Silo editing retains its saved profile and credential, then saves the picked replacement", async () => {
  const { requests, router } = serve((path, init) =>
    path === "/api/connections"
      ? [siloConnection]
      : path === "/api/connections/silo%2Fone/profiles"
        ? [
            { id: "old-profile", name: "Original" },
            { id: "new-profile", name: "Soren" },
          ]
        : path === "/api/connections/silo%2Fone/libraries"
          ? []
          : path === "/api/connections/silo%2Fone" && init?.method === "PUT"
            ? siloConnection
            : undefined
  )
  router.history.push("/connections")
  await router.load()
  fireEvent.click(await screen.findByRole("button", { name: "Edit Silo" }))
  expect(screen.getByRole("combobox", { name: "Silo profile" })).toHaveProperty("value", "old-profile")
  expect(screen.getByLabelText("Silo API key")).toHaveProperty("value", "")
  fireEvent.click(screen.getByRole("button", { name: "Load profiles" }))
  await screen.findByRole("option", { name: "Soren" })
  expect(screen.getByRole("combobox", { name: "Silo profile" })).toHaveProperty("value", "old-profile")
  const discovery = requests.find(request => request.path.endsWith("/profiles"))
  expect(discovery?.body).toMatchObject({ profileId: "old-profile" })
  expect(discovery?.body).not.toHaveProperty("credential")
  fireEvent.change(screen.getByRole("combobox", { name: "Silo profile" }), { target: { value: "new-profile" } })
  fireEvent.click(screen.getByRole("button", { name: "Next: select libraries" }))
  fireEvent.click(await screen.findByRole("button", { name: "Save connection" }))
  await waitFor(() => expect(requests.some(request => request.method === "PUT")).toBe(true))
  expect(requests.find(request => request.method === "PUT")?.body).toMatchObject({ profileId: "new-profile" })
  expect(requests.find(request => request.method === "PUT")?.body).not.toHaveProperty("credential")
})

test("Silo profile discovery recovers from empty and failed responses and invalidates stale choices", async () => {
  let result: unknown = []
  const { requests, router } = serve(path =>
    path === "/api/connections" ? [] : path === "/api/connections/profiles" ? result : undefined
  )
  router.history.push("/connections")
  await router.load()
  fireEvent.click(await screen.findByRole("button", { name: "Add connection" }))
  fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Silo" } })
  fireEvent.change(screen.getByLabelText("URL"), { target: { value: "http://silo:8080" } })
  fireEvent.change(screen.getByLabelText("Silo API key"), { target: { value: "secret" } })
  expect(screen.getByRole("button", { name: "Next: select libraries" })).toHaveProperty("disabled", true)
  fireEvent.click(screen.getByRole("button", { name: "Load profiles" }))
  expect(await screen.findByText("This server returned no profiles.")).toBeTruthy()
  expect(screen.getByRole("button", { name: "Next: select libraries" })).toHaveProperty("disabled", true)
  result = new Response(JSON.stringify({ code: "silo_request_failed", error: "GET /api/v2/profiles: 403 Forbidden" }), {
    status: 502,
    headers: { "Content-Type": "application/json" },
  })
  fireEvent.click(screen.getByRole("button", { name: "Load profiles" }))
  expect((await screen.findByRole("alert")).textContent).toBe("GET /api/v2/profiles: 403 Forbidden")
  result = [{ id: "owner", name: "Owner" }]
  fireEvent.click(screen.getByRole("button", { name: "Load profiles" }))
  await screen.findByRole("option", { name: "Owner" })
  fireEvent.change(screen.getByRole("combobox", { name: "Silo profile" }), { target: { value: "owner" } })
  expect(screen.getByRole("button", { name: "Next: select libraries" })).toHaveProperty("disabled", false)
  fireEvent.change(screen.getByLabelText("Silo API key"), { target: { value: "replacement" } })
  expect(screen.queryByRole("option", { name: "Owner" })).toBeNull()
  expect(screen.getByRole("button", { name: "Next: select libraries" })).toHaveProperty("disabled", true)
  fireEvent.click(screen.getByRole("button", { name: "Load profiles" }))
  await screen.findByRole("option", { name: "Owner" })
  fireEvent.change(screen.getByRole("combobox", { name: "Silo profile" }), { target: { value: "owner" } })
  fireEvent.change(screen.getByLabelText("URL"), { target: { value: "http://other-silo:8080" } })
  expect(screen.queryByRole("option", { name: "Owner" })).toBeNull()
  expect(screen.getByRole("button", { name: "Next: select libraries" })).toHaveProperty("disabled", true)
  expect(requests.every(request => !request.path.startsWith("http://silo"))).toBe(true)
})

test("all arr cards show their full webhook URL, copy it and report stored credential state", async () => {
  const writeText = vi.fn<(text: string) => Promise<void>>(async () => undefined)
  vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } })
  const kinds = ["radarr", "sonarr", "lidarr"]
  const { router } = serve(path =>
    path === "/api/connections"
      ? kinds.map((kind, index) => ({
          ...savedConnection,
          id: kind,
          kind,
          name: kind,
          webhookURL: `https://curatebrr.example/webhooks/arr/${kind}`,
          webhookCredentialsSet: index !== 1,
        }))
      : undefined
  )
  router.history.push("/connections")
  await router.load()
  for (const kind of kinds) {
    const url = `https://curatebrr.example/webhooks/arr/${kind}`
    const urlText = await screen.findByText(url)
    const card = urlText.closest("article")
    if (!card) throw new Error("Webhook setup has no connection card")
    expect(
      within(card).getByText(kind === "sonarr" ? "Webhook credentials not set" : "Webhook credentials set")
    ).toBeTruthy()
    fireEvent.click(within(card).getByRole("button", { name: `Copy ${kind} webhook URL` }))
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(url))
  }
})

test("an unset publicURL explains webhook configuration for every arr without a copy button", async () => {
  const { router } = serve(path =>
    path === "/api/connections"
      ? ["radarr", "sonarr", "lidarr"].map(kind => ({ ...savedConnection, id: kind, kind, name: kind }))
      : undefined
  )
  router.history.push("/connections")
  await router.load()
  expect(await screen.findAllByText(/Set publicURL in config\.toml/)).toHaveLength(3)
  expect(screen.queryByRole("button", { name: /Copy .* webhook URL/ })).toBeNull()
  expect(screen.getAllByText("Webhook credentials not set")).toHaveLength(3)
})

const savedMovie = {
  id: "moon",
  connectionId: "radarr/one",
  ownerId: "owner",
  state: "accepted",
  problem: "",
  qualityProfileId: 4,
  rootFolderPath: "/movies",
  createdAt: "2026-11-16T10:00:00Z",
  updatedAt: "2026-11-16T10:00:00Z",
  kind: "movie",
  title: "Moon",
  posterUrl: "https://art.example/moon.jpg",
  arrUrl: "https://radarr.example/movie/moon",
  arrStatus: "imported",
  mediaServers: [
    {
      connectionId: "silo",
      name: "Silo",
      kind: "silo",
      status: "matched",
      url: "https://silo.example",
      nativeUrl: "https://silo.example/item/movie-tmdb-17431",
    },
  ],
  tmdbId: 17431,
  movie: {
    id: 101,
    tmdbId: 17431,
    imdbId: "",
    title: "Moon",
    titleSlug: "moon",
    year: 2009,
    overview: "",
    hasFile: false,
  },
}

test("Requests lists every saved kind, and opens each on its title page", async () => {
  const records = [
    {
      ...savedMovie,
      id: "release",
      kind: "release",
      title: "Discovery",
      artistMbid: "artist",
      releaseGroupId: "release",
      movie: undefined,
      tmdbId: undefined,
      arrStatus: undefined,
      arrUrl: undefined,
      mediaServers: undefined,
      posterUrl: "https://art.example/discovery.jpg",
    },
    {
      ...savedMovie,
      id: "artist",
      kind: "artist",
      title: "Daft Punk",
      artistMbid: "artist",
      movie: undefined,
      tmdbId: undefined,
      arrStatus: undefined,
      arrUrl: undefined,
      mediaServers: undefined,
      posterUrl: undefined,
    },
    {
      ...savedMovie,
      id: "tv",
      kind: "series",
      title: "Signal lost",
      tvdbId: 1234,
      movie: undefined,
      tmdbId: undefined,
      series: null,
      seasons: [1],
      allSeasons: false,
      progress: { total: 3, current: 1, downloading: 0 },
    },
    savedMovie,
    {
      ...savedMovie,
      id: "missing",
      title: "Missing movie",
      arrStatus: "missing",
      movie: { ...savedMovie.movie, hasFile: true },
    },
    {
      ...savedMovie,
      id: "removed",
      title: "Removed movie",
      arrStatus: "removed",
      movie: { ...savedMovie.movie, hasFile: true },
    },
    {
      ...savedMovie,
      id: "retained",
      title: "",
      movie: null,
      arrStatus: undefined,
      arrUrl: undefined,
      mediaServers: undefined,
      posterUrl: undefined,
    },
  ]
  const { router } = serve(path =>
    path === "/api/connections"
      ? [savedConnection]
      : path === "/api/requests"
        ? records
        : path.startsWith("/api/requests/search?")
          ? [savedMovie.movie]
          : path.startsWith("/api/requests/options?")
            ? popupOptions
            : path.startsWith("/api/requests/details?")
              ? { status: "unavailable", reason: "No TMDB key" }
              : path === "/api/titles/movie/17431/watch"
                ? { plays: 0, shortPlays: 0, lastPlayedAt: null, viewers: [], units: [] }
                : path === "/api/titles/movie/17431/refresh"
                  ? { rows: [], events: [] }
                  : undefined
  )
  fireEvent.click(
    within(await screen.findByRole("navigation", { name: "Primary" })).getByRole("link", { name: "Requests" })
  )
  await screen.findByRole("link", { name: "View request: Moon" })
  expect(
    screen
      .getAllByRole("link", { name: /^View request:/ })
      .map(link => [link.getAttribute("aria-label"), link.getAttribute("href")])
  ).toEqual([
    ["View request: Discovery", "/artist/artist?connectionId=radarr%2Fone&requestId=release"],
    ["View request: Daft Punk", "/artist/artist?connectionId=radarr%2Fone&requestId=artist"],
    ["View request: Signal lost", "/tv/1234?connectionId=radarr%2Fone&requestId=tv"],
    ["View request: Moon", "/movie/17431?connectionId=radarr%2Fone&requestId=moon"],
    ["View request: Missing movie", "/movie/17431?connectionId=radarr%2Fone&requestId=missing"],
    ["View request: Removed movie", "/movie/17431?connectionId=radarr%2Fone&requestId=removed"],
    ["View request: Movie · TMDB 17431", "/movie/17431?connectionId=radarr%2Fone&requestId=retained"],
  ])
  const filter = screen.getByRole("searchbox", { name: "Filter requests by title" })
  fireEvent.change(filter, { target: { value: "Signal" } })
  fireEvent.change(screen.getByLabelText("Filter requests by type"), { target: { value: "tv" } })
  await screen.findByText("1 of 7 requests")
  expect(router.state.location.search).toMatchObject({ find: "Signal", media: "tv" })
  fireEvent.click(screen.getByRole("button", { name: "Clear filters" }))
  await screen.findByText("7 of 7 requests")
  fireEvent.change(filter, { target: { value: "mOOn" } })
  await screen.findByText("1 of 7 requests")
  expect(router.state.location.search).toMatchObject({ find: "mOOn" })
  fireEvent.change(screen.getByLabelText("Filter requests by type"), { target: { value: "tv" } })
  await screen.findByText("No requests match these filters.")
  fireEvent.click(screen.getByRole("button", { name: "Clear filters" }))
  await screen.findByText("7 of 7 requests")
  const cover = screen.getByRole("img", { name: "Discovery poster" })
  expect(cover.getAttribute("src")).toBe(
    `/api/music-art/album/release?name=Discovery&artistId=artist&sources=${encodeURIComponent(browserSources)}`
  )
  expect(screen.getByRole("img", { name: "Daft Punk poster" }).getAttribute("src")).toBe(
    `/api/music-art/artist/artist?name=Daft+Punk&sources=${encodeURIComponent(browserSources)}`
  )
  fireEvent.error(cover)
  expect(cover.getAttribute("src")).toBe("https://art.example/discovery.jpg")
  fireEvent.error(cover)
  expect(screen.queryByRole("img", { name: "Discovery poster" })).toBeNull()
  expect(screen.getByRole("img", { name: "Moon poster" }).getAttribute("src")).toBe(savedMovie.posterUrl)
  const moon = screen.getByRole("link", { name: "View request: Moon", description: /Imported/ }).closest("article")
  if (!moon) throw new Error("Expected request or connection row")
  fireEvent.click(within(moon).getByText(/Sources and links/))
  expect(
    within(moon)
      .getByRole("link", { name: /Radarr/ })
      .getAttribute("href")
  ).toBe(savedMovie.arrUrl)
  expect(within(moon).getByText("In library")).toBeTruthy()
  expect(
    within(moon)
      .getAllByRole("presentation")
      .map(logo => logo.getAttribute("src"))
  ).toEqual(["/radarr.svg", "/silo.png"])
  expect(within(moon).getByRole("img", { name: "Imported, step 4 of 6" })).toBeTruthy()
  const missing = screen.getByRole("link", { name: "View request: Missing movie" }).closest("article")
  if (!missing) throw new Error("Expected request or connection row")
  expect(within(missing).getByRole("img", { name: "Accepted by Radarr, step 1 of 6" })).toBeTruthy()
  const removed = screen.getByRole("link", { name: "View request: Removed movie" }).closest("article")
  if (!removed) throw new Error("Expected request or connection row")
  expect(within(removed).getByRole("img", { name: "Removed, step 1 of 6" })).toBeTruthy()
  const retained = screen.getByRole("link", { name: /View request: Movie · TMDB/ }).closest("article")
  if (!retained) throw new Error("Expected request or connection row")
  expect(within(retained).getAllByRole("link")).toHaveLength(1)
  fireEvent.click(within(moon).getByRole("link", { name: "View request: Moon" }))
  const page = await screen.findByRole("article", { name: "Moon" })
  expect(router.state.location.pathname).toBe("/movie/17431")
  expect(router.state.location.search).toEqual({ connectionId: "radarr/one", requestId: "moon" })
  const block = await within(page).findByRole("region", { name: "Request" })
  expect(within(block).getByRole("img", { name: "Imported, step 4 of 6" })).toBeTruthy()
  const timeline = within(block).getByRole("list")
  expect(within(timeline).getByText("Requested", { exact: true })).toBeTruthy()
  expect(within(timeline).getAllByRole("time")[0].getAttribute("datetime")).toBe(savedMovie.createdAt)
  expect(within(timeline).queryByText("Confirmed", { exact: true })).toBeNull()
})

test.each([false, true])("the title page describes All seasons with Specials=%s", async specials => {
  const record = {
    ...savedMovie,
    id: "tv",
    kind: "series",
    title: "Example series",
    tvdbId: 1234,
    movie: undefined,
    tmdbId: undefined,
    series: null,
    seasons: specials ? [0, 1] : [1],
    allSeasons: true,
    progress: { total: 3, current: 1, downloading: 0 },
  }
  const { router, requests } = serve(path =>
    path === "/api/connections"
      ? [{ ...savedConnection, kind: "sonarr" }]
      : path === "/api/requests"
        ? [record]
        : path === "/api/requests/tv"
          ? record
          : path.startsWith("/api/requests/search?")
            ? [popupSeries]
            : path.startsWith("/api/requests/options?")
              ? popupOptions
              : path.startsWith("/api/requests/details?")
                ? { status: "unavailable", reason: "No TMDB key" }
                : path === "/api/titles/series/1234/watch"
                  ? { plays: 0, shortPlays: 0, lastPlayedAt: null, viewers: [], units: [] }
                  : path === "/api/titles/series/1234/refresh"
                    ? { rows: [], events: [] }
                    : undefined
  )
  router.history.push("/tv/1234")
  await router.load()
  const block = await screen.findByRole("region", { name: "Request" })
  expect(requests.filter(r => r.path.split("?")[0] === "/api/requests").map(r => r.path)).toEqual([
    "/api/requests?identity=tvdb%3A1234",
  ])
  expect(within(block).getByText(/All current and future seasons/).textContent).toContain(
    specials ? "All current and future seasons, including Specials" : "All current and future seasons"
  )
  if (!specials) expect(within(block).queryByText(/including Specials/)).toBeNull()
})

test("a failed request list read shows on the title page and Retry brings the Request block back", async () => {
  let failed = true
  const { router } = serve(path =>
    path === "/api/connections"
      ? [savedConnection]
      : path === "/api/requests"
        ? failed
          ? new Response(JSON.stringify({ error: "Saved requests unavailable" }), { status: 500 })
          : [savedMovie]
        : path === `/api/requests/${savedMovie.id}`
          ? savedMovie
          : path.startsWith("/api/requests/search?")
            ? [savedMovie.movie]
            : path.startsWith("/api/requests/options?")
              ? popupOptions
              : path.startsWith("/api/requests/details?")
                ? { status: "unavailable", reason: "No TMDB key" }
                : path === "/api/titles/movie/17431/watch"
                  ? { plays: 0, shortPlays: 0, lastPlayedAt: null, viewers: [], units: [] }
                  : path === "/api/titles/movie/17431/refresh"
                    ? { rows: [], events: [] }
                    : undefined
  )
  router.history.push("/movie/17431")
  await router.load()
  const page = await screen.findByRole("article", { name: "Moon" })
  const alert = (await within(page).findByText("Saved requests unavailable")).closest("[role=alert]") as HTMLElement
  failed = false
  fireEvent.click(within(alert).getByRole("button", { name: "Try again" }))
  expect(await within(page).findByRole("region", { name: "Request" })).toBeTruthy()
})

test("the title page reads waiting work amber, names a hold's reason, keeps a mismatch beside it and says what each event did", async () => {
  const record = {
    ...savedMovie,
    progressProblems: ["Silo is currently unreadable", "Awaiting Silo current-file agreement"],
  }
  const held = "Silo was unavailable when this refresh was due. Held work resumes after the folder's quiet period."
  const { router } = serve(path =>
    path === "/api/connections"
      ? [savedConnection]
      : path === "/api/requests"
        ? [record]
        : path === `/api/requests/${record.id}`
          ? record
          : path.startsWith("/api/requests/search?")
            ? [savedMovie.movie]
            : path.startsWith("/api/requests/options?")
              ? popupOptions
              : path.startsWith("/api/requests/details?")
                ? { status: "unavailable", reason: "No TMDB key" }
                : path === "/api/titles/movie/17431/watch"
                  ? { plays: 0, shortPlays: 0, lastPlayedAt: null, viewers: [], units: [] }
                  : path === "/api/titles/movie/17431/refresh"
                    ? {
                        rows: [
                          {
                            id: "held",
                            serverId: "silo",
                            server: "Silo",
                            serverKind: "silo",
                            arr: "Radarr",
                            sourceKind: "radarr",
                            state: "Held",
                            note: held,
                            folder: "/movies/Moon",
                            at: "2026-12-03T20:41:00Z",
                            sentAt: null,
                            retryAt: null,
                            finishedAt: null,
                            receipt: [],
                            mismatch: {
                              id: "mismatch/moon",
                              expected: [{ path: "/movies/Moon/Moon.mkv", size: 100 }],
                              actual: [{ path: "/movies/Moon/old.mkv", size: 90 }],
                              since: "2026-12-02T10:00:00Z",
                              notified: true,
                            },
                          },
                        ],
                        events: [
                          {
                            id: "import",
                            occurredAt: "2026-12-03T20:40:00Z",
                            server: "Radarr",
                            state: "Import",
                            detail: "Radarr imported the file.",
                          },
                        ],
                      }
                    : undefined
  )
  router.history.push("/movie/17431")
  await router.load()
  const request = await screen.findByRole("region", { name: "Request" })
  expect(
    within(request)
      .getAllByRole("status")
      .map(status => status.textContent)
  ).toContain("Awaiting Silo current-file agreement")
  expect(within(request).getByRole("alert").textContent).toBe("Silo is currently unreadable")
  const refresh = await screen.findByRole("region", { name: "Refresh and confirmation" })
  expect(within(refresh).getByText(new RegExp(`^${held} Last activity`))).toBeTruthy()
  expect(within(refresh).getByText("Held")).toBeTruthy()
  expect(within(refresh).getByText("Mismatch")).toBeTruthy()
  const paths = refresh.querySelectorAll(".difference .file-line p")
  expect(Array.from(paths, path => path.textContent)).toEqual(["/movies/Moon/Moon.mkv", "/movies/Moon/old.mkv"])
  expect(paths[1].querySelector("mark")?.textContent).toBe("old")
  expect(within(refresh).getByRole("link", { name: "Open in Mismatches" })).toBeTruthy()
  expect(within(refresh).getByRole("link", { name: "Media servers" }).getAttribute("href")).toBe("/servers")
  const events = screen.getByRole("region", { name: "Event log" })
  expect(within(events).getByText("Radarr imported the file.")).toBeTruthy()
  expect(within(events).getByRole("time").textContent).not.toBe("Not recorded")
})

test("Requests recovers from a failed load to its empty state through Try again", async () => {
  let failed = true
  const { router } = serve(path =>
    path === "/api/connections"
      ? []
      : path === "/api/requests"
        ? failed
          ? new Response(JSON.stringify({ error: "Saved requests unavailable" }), { status: 500 })
          : []
        : undefined
  )
  router.history.push("/requests")
  await router.load()
  await screen.findByRole("alert")
  failed = false
  fireEvent.click(screen.getByRole("button", { name: "Try again" }))
  expect(await screen.findByRole("link", { name: "Search for a movie or TV series" })).toBeTruthy()
  expect(screen.queryByRole("link", { name: /^View request:/ })).toBeNull()
})

test.each([
  { id: "moon", record: savedMovie, href: "/movie/17431?connectionId=radarr%2Fone&requestId=moon" },
  {
    id: "release",
    record: {
      ...savedMovie,
      id: "release",
      kind: "release",
      artistMbid: "artist-id",
      releaseGroupId: "release",
      movie: undefined,
      tmdbId: undefined,
    },
    href: "/artist/artist-id?connectionId=radarr%2Fone&requestId=release",
  },
  { id: "gone", record: null, href: "/requests" },
])("an old Requests link with requestId=$id opens its title page", async ({ id, record, href }) => {
  const { router } = serve(path =>
    path === `/api/requests/${id}`
      ? (record ?? new Response(JSON.stringify({ error: "Request not found" }), { status: 404 }))
      : path === "/api/requests"
        ? []
        : path === "/api/connections"
          ? []
          : path.startsWith("/api/") && !path.startsWith("/api/auth")
            ? new Response(null, { status: 503 })
            : undefined
  )
  router.history.push(`/requests?requestId=${id}`)
  await router.load()
  await waitFor(() => expect(router.state.location.href).toBe(href))
})

test("series type changes the resolved defaults and is sent with a TV request", async () => {
  const { TitleRequest } = await import("@/components/catalog")
  const options = {
    qualityProfiles: [
      { id: 4, name: "HD" },
      { id: 7, name: "Anime HD" },
    ],
    rootFolders: [
      { id: 1, path: "/tv" },
      { id: 2, path: "/anime" },
    ],
    defaults: { qualityProfileId: 4, rootFolderPath: "/tv", anime: { qualityProfileId: 7, rootFolderPath: "/anime" } },
  }
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  const fetcher = vi.fn(async (path: RequestInfo | URL, init?: RequestInit) => {
    if (path !== "/api/requests/preview") return Response.json({ error: "rejected fixture" }, { status: 400 })
    const input = JSON.parse(String(init?.body))
    const anime = input.seriesType === "anime"
    return Response.json({
      ...popupPreview,
      connectionId: "sonarr",
      options,
      qualityProfileId: input.qualityProfileId ?? (anime ? 7 : 4),
      rootFolderPath: anime ? "/anime" : "/tv",
      routeToken: input.seriesType,
    })
  })
  vi.stubGlobal("fetch", fetcher)
  render(
    <RouterContextProvider router={createAppRouter(createMemoryHistory())}>
      <GroupContext.Provider value={ownerGroups()}>
        <QueryClientProvider client={client}>
          <TitleRequest
            connection={{ ...savedConnection, id: "sonarr", kind: "sonarr" }}
            title={{
              kind: "tv",
              series: {
                id: 0,
                tvdbId: 1234,
                title: "Anime title",
                titleSlug: "anime",
                year: 2026,
                overview: "",
                seriesType: "anime",
                monitored: false,
                monitorNewItems: "none",
                qualityProfileId: 0,
                rootFolderPath: "",
                seasons: [{ seasonNumber: 1, monitored: false }],
              },
            }}
            onSubmitted={() => {}}
          />
        </QueryClientProvider>
      </GroupContext.Provider>
    </RouterContextProvider>
  )
  expect(await screen.findByLabelText("Series type")).toHaveProperty("value", "anime")
  expect(screen.getByRole("option", { name: "Anime HD (default)" })).toHaveProperty("selected", true)
  expect(screen.getByRole("option", { name: "/anime (default)" })).toHaveProperty("selected", true)
  fireEvent.click(screen.getByRole("switch", { name: "Season 1" }))
  expect(screen.getByRole("button", { name: "Request missing episodes" })).toHaveProperty("disabled", false)
  fireEvent.change(screen.getByLabelText("Series type"), { target: { value: "standard" } })
  await waitFor(() => expect(screen.getByRole("option", { name: "HD (default)" })).toHaveProperty("selected", true))
  expect(screen.getByRole("option", { name: "/tv (default)" })).toHaveProperty("selected", true)
  fireEvent.change(screen.getByLabelText("Quality profile"), { target: { value: "7" } })
  await waitFor(() => expect(screen.getByLabelText("Quality profile")).toHaveProperty("value", "7"))
  fireEvent.change(screen.getByLabelText("Series type"), { target: { value: "daily" } })
  fireEvent.click(await screen.findByRole("button", { name: "Confirm destination" }))
  expect(screen.getByLabelText("Quality profile")).toHaveProperty("value", "7")
  fireEvent.click(screen.getByRole("button", { name: "Request missing episodes" }))
  await screen.findByRole("alert")
  const submission = fetcher.mock.calls.find(([path]) => path === "/api/requests")
  expect(JSON.parse(String(submission?.[1]?.body))).toEqual({
    connectionId: "sonarr",
    tvdbId: 1234,
    seasons: [1],
    allSeasons: false,
    seriesType: "daily",
    qualityProfileId: 7,
    routeToken: "daily",
  })
})

const arrOptions = {
  qualityProfiles: [
    { id: 4, name: "HD" },
    { id: 7, name: "Anime HD" },
  ],
  rootFolders: [
    { id: 1, path: "/tv" },
    { id: 2, path: "/anime" },
  ],
  defaults: { qualityProfileId: 4, rootFolderPath: "/tv" },
}

test("Connections edits request defaults inline for each arr and loads them only when opened", async () => {
  const connections = ["radarr", "sonarr", "lidarr"].map(kind => ({ ...savedConnection, id: kind, name: kind, kind }))
  const { router, requests } = serve(path =>
    path === "/api/connections" ? connections : path.startsWith("/api/requests/options?") ? arrOptions : undefined
  )
  router.history.push("/connections")
  await router.load()
  await screen.findByRole("button", { name: "Edit sonarr" })
  expect(requests.some(request => request.path.startsWith("/api/requests/options?"))).toBe(false)
  for (const kind of ["radarr", "sonarr", "lidarr"]) {
    fireEvent.click(screen.getByRole("button", { name: `Edit ${kind}` }))
    const dialog = await screen.findByRole("dialog", { name: `Edit ${kind}` })
    await within(dialog).findAllByLabelText("Quality profile")
    expect(within(dialog).getByRole("heading", { name: "Request defaults" })).toBeTruthy()
    if (kind === "sonarr") {
      expect(within(dialog).getByRole("group", { name: "Series" })).toBeTruthy()
      expect(within(dialog).getByRole("group", { name: "Anime" })).toBeTruthy()
      expect(within(dialog).getAllByRole("option", { name: "Same as series" })).toHaveLength(2)
    }
    if (kind === "radarr")
      expect(within(dialog).getByLabelText("Minimum availability")).toHaveProperty("value", "inCinemas")
    fireEvent.click(within(dialog).getByRole("button", { name: "Close panel" }))
  }
})

test("Save connection stores Sonarr anime defaults after the connection and clears its edit link", async () => {
  const connection = { ...savedConnection, id: "sonarr", kind: "sonarr", name: "Sonarr" }
  const { router, requests } = serve(path =>
    path === "/api/connections"
      ? [connection]
      : path.startsWith("/api/requests/options?")
        ? arrOptions
        : path.startsWith("/api/requests/defaults?")
          ? {}
          : path === "/api/connections/sonarr"
            ? connection
            : undefined
  )
  router.history.push("/connections?edit=sonarr")
  await router.load()
  const dialog = await screen.findByRole("dialog", { name: "Edit Sonarr" })
  const anime = await within(dialog).findByRole("group", { name: "Anime" })
  fireEvent.change(within(anime).getByLabelText("Quality profile"), { target: { value: "7" } })
  fireEvent.change(within(anime).getByLabelText("Root folder"), { target: { value: "/anime" } })
  fireEvent.click(within(dialog).getByRole("button", { name: "Save connection" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  const writes = requests.filter(request => request.method === "PUT")
  expect(writes.map(request => request.path)).toEqual([
    "/api/connections/sonarr",
    "/api/requests/defaults?connectionId=sonarr",
  ])
  expect(writes[1]?.body).toEqual({
    qualityProfileId: 4,
    rootFolderPath: "/tv",
    anime: { qualityProfileId: 7, rootFolderPath: "/anime" },
  })
  await waitFor(() => expect(router.state.location.searchStr).toBe(""))
})

test("untouched unset defaults do not block connection saving", async () => {
  const { router, requests } = serve(path =>
    path === "/api/connections"
      ? [savedConnection]
      : path.startsWith("/api/requests/options?")
        ? { ...arrOptions, defaults: { qualityProfileId: 0, rootFolderPath: "" } }
        : path === "/api/connections/radarr%2Fone"
          ? savedConnection
          : undefined
  )
  router.history.push("/connections?edit=radarr%2Fone")
  await router.load()
  const dialog = await screen.findByRole("dialog", { name: "Edit Radarr" })
  await within(dialog).findByLabelText("Quality profile")
  fireEvent.click(within(dialog).getByRole("button", { name: "Save connection" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(requests.filter(request => request.method === "PUT").map(request => request.path)).toEqual([
    "/api/connections/radarr%2Fone",
  ])
})

test("changed incomplete defaults show an inline message, keep editing and write nothing", async () => {
  const { router, requests } = serve(path =>
    path === "/api/connections"
      ? [savedConnection]
      : path.startsWith("/api/requests/options?")
        ? arrOptions
        : path === "/api/connections/radarr%2Fone"
          ? savedConnection
          : undefined
  )
  router.history.push("/connections?edit=radarr%2Fone")
  await router.load()
  const dialog = await screen.findByRole("dialog", { name: "Edit Radarr" })
  fireEvent.change(await within(dialog).findByLabelText("Quality profile"), { target: { value: "" } })
  fireEvent.click(within(dialog).getByRole("button", { name: "Save connection" }))
  expect(await within(dialog).findByText("choose a quality profile and root folder")).toBeTruthy()
  expect(screen.getByRole("dialog", { name: "Edit Radarr" })).toBeTruthy()
  expect(requests.filter(request => request.method === "PUT")).toEqual([])
})

test("changing an arr connection's kind hides the old kind's defaults", async () => {
  const { router } = serve(path =>
    path === "/api/connections" ? [savedConnection] : path.startsWith("/api/requests/options?") ? arrOptions : undefined
  )
  router.history.push("/connections?edit=radarr%2Fone")
  await router.load()
  const dialog = await screen.findByRole("dialog", { name: "Edit Radarr" })
  await within(dialog).findByLabelText("Minimum availability")
  fireEvent.change(within(dialog).getByLabelText("Kind"), { target: { value: "sonarr" } })
  expect(within(dialog).queryByRole("heading", { name: "Request defaults" })).toBeNull()
  expect(within(dialog).getByText("Set request defaults after saving this connection.")).toBeTruthy()
})

test("changing an arr connection's URL hides defaults loaded from the old server", async () => {
  const { router } = serve(path =>
    path === "/api/connections" ? [savedConnection] : path.startsWith("/api/requests/options?") ? arrOptions : undefined
  )
  router.history.push("/connections?edit=radarr%2Fone")
  await router.load()
  const dialog = await screen.findByRole("dialog", { name: "Edit Radarr" })
  await within(dialog).findByLabelText("Minimum availability")
  fireEvent.change(within(dialog).getByLabelText("URL"), { target: { value: "http://other-radarr:7878" } })
  expect(within(dialog).queryByRole("heading", { name: "Request defaults" })).toBeNull()
  expect(within(dialog).getByText("Set request defaults after saving this connection.")).toBeTruthy()
})

test("saving a changed arr URL drops request defaults loaded from the old server", async () => {
  let url = savedConnection.url
  let optionReads = 0
  const { router } = serve((path, init) => {
    if (path === "/api/connections") return [{ ...savedConnection, url }]
    if (path.startsWith("/api/requests/options?"))
      return ++optionReads === 1
        ? arrOptions
        : new Response(JSON.stringify({ error: "Arr options unavailable" }), { status: 502 })
    if (path === "/api/connections/radarr%2Fone" && init?.method === "PUT") {
      url = "http://other-radarr:7878"
      return { ...savedConnection, url }
    }
  })
  router.history.push("/connections?edit=radarr%2Fone")
  await router.load()
  const dialog = await screen.findByRole("dialog", { name: "Edit Radarr" })
  await within(dialog).findByLabelText("Minimum availability")
  fireEvent.change(within(dialog).getByLabelText("URL"), { target: { value: "http://other-radarr:7878" } })
  fireEvent.change(within(dialog).getByLabelText("API key"), { target: { value: "new-key" } })
  fireEvent.click(within(dialog).getByRole("button", { name: "Save connection" }))
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Edit Radarr" })).toBeNull())
  fireEvent.click(screen.getByRole("button", { name: "Edit Radarr" }))
  const reopened = await screen.findByRole("dialog", { name: "Edit Radarr" })
  await within(reopened).findByRole("alert")
  expect(within(reopened).queryByLabelText("Minimum availability")).toBeNull()
})

test("failed connection saving never writes edited defaults", async () => {
  const { router, requests } = serve((path, init) =>
    path === "/api/connections"
      ? [savedConnection]
      : path.startsWith("/api/requests/options?")
        ? arrOptions
        : init?.method === "PUT"
          ? new Response(JSON.stringify({ error: "Connection unavailable" }), { status: 502 })
          : undefined
  )
  router.history.push("/connections?edit=radarr%2Fone")
  await router.load()
  const dialog = await screen.findByRole("dialog", { name: "Edit Radarr" })
  fireEvent.change(await within(dialog).findByLabelText("Quality profile"), { target: { value: "7" } })
  fireEvent.click(within(dialog).getByRole("button", { name: "Save connection" }))
  await within(dialog).findByRole("alert")
  expect(requests.filter(request => request.method === "PUT")).toHaveLength(1)
})

test("saved defaults refetch replaces a stale draft without resetting connection edits", async () => {
  const { router, queryClient, requests } = serve(path =>
    path === "/api/connections"
      ? [savedConnection]
      : path.startsWith("/api/requests/options?")
        ? arrOptions
        : path === "/api/connections/radarr%2Fone"
          ? savedConnection
          : undefined
  )
  router.history.push("/connections?edit=radarr%2Fone")
  await router.load()
  const dialog = await screen.findByRole("dialog", { name: "Edit Radarr" })
  fireEvent.change(await within(dialog).findByLabelText("Quality profile"), { target: { value: "7" } })
  fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "Renamed Radarr" } })
  await act(async () => {
    queryClient.setQueryData(requestOptions(savedConnection.id).queryKey, {
      ...arrOptions,
      defaults: { qualityProfileId: 4, rootFolderPath: "/anime", minimumAvailability: "released" },
    })
  })
  await waitFor(() => expect(within(dialog).getByLabelText("Quality profile")).toHaveProperty("value", "4"))
  expect(within(dialog).getByLabelText("Root folder")).toHaveProperty("value", "/anime")
  expect(within(dialog).getByLabelText("Name")).toHaveProperty("value", "Renamed Radarr")
  fireEvent.click(within(dialog).getByRole("button", { name: "Save connection" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(requests.filter(request => request.method === "PUT")).toHaveLength(1)
})

test("new arr connections explain when request defaults can be set and unknown edit ids open nothing", async () => {
  const { router } = serve(path => (path === "/api/connections" ? [savedConnection] : undefined))
  router.history.push("/connections?edit=unknown")
  await router.load()
  await screen.findByRole("button", { name: "Edit Radarr" })
  expect(screen.queryByRole("dialog")).toBeNull()
  fireEvent.click(screen.getByRole("button", { name: "Add connection" }))
  const dialog = await screen.findByRole("dialog", { name: "Add connection" })
  fireEvent.change(within(dialog).getByLabelText("Kind"), { target: { value: "sonarr" } })
  expect(within(dialog).getByText("Set request defaults after saving this connection.")).toBeTruthy()
  expect(within(dialog).queryByLabelText("Quality profile")).toBeNull()
  fireEvent.click(within(dialog).getByRole("button", { name: "Close panel" }))
  expect(screen.queryByRole("dialog")).toBeNull()
})

test("request options failure stays inline and leaves connection fields and saving usable", async () => {
  const { router, requests } = serve(path =>
    path === "/api/connections"
      ? [savedConnection]
      : path.startsWith("/api/requests/options?")
        ? new Response(JSON.stringify({ error: "Arr options unavailable" }), { status: 502 })
        : path === "/api/connections/radarr%2Fone"
          ? savedConnection
          : undefined
  )
  router.history.push("/connections?edit=radarr%2Fone")
  await router.load()
  const dialog = await screen.findByRole("dialog", { name: "Edit Radarr" })
  expect(within(dialog).getByRole("heading", { name: "Request defaults" })).toBeTruthy()
  await within(dialog).findByRole("alert")
  fireEvent.click(within(dialog).getByRole("button", { name: "Try again" }))
  await waitFor(() =>
    expect(requests.filter(request => request.path.startsWith("/api/requests/options?")).length).toBe(2)
  )
  expect(requests.some(request => request.method === "PUT")).toBe(false)
  fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "New name" } })
  fireEvent.click(within(dialog).getByRole("button", { name: "Save connection" }))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(requests.filter(request => request.method === "PUT").map(request => request.path)).toEqual([
    "/api/connections/radarr%2Fone",
  ])
})

test("a cleared request select keeps its placeholder when a default exists", () => {
  render(<Settings options={popupOptions} profile="" root="" setProfile={() => undefined} setRoot={() => undefined} />)
  expect(screen.getByRole("combobox", { name: "Quality profile" })).toHaveProperty("value", "")
  expect(screen.getByRole("option", { name: "Choose quality profile" })).toHaveProperty("selected", true)
  expect(screen.getByRole("option", { name: "Choose root folder" })).toHaveProperty("selected", true)
})

test.each([
  ["movie", "failed"],
  ["tv", "empty"],
] as const)("%s title status survives an %s arr lookup", async (kind, outcome) => {
  const arr = kind === "movie" ? "Radarr" : "Sonarr"
  const identity = kind === "movie" ? "tmdb:17431" : "tvdb:1234"
  const { router, requests } = serve(path => {
    if (path === "/api/connections") return [{ ...savedConnection, kind: kind === "movie" ? "radarr" : "sonarr" }]
    if (path === "/api/requests") return []
    if (path.startsWith("/api/requests/search?"))
      return outcome === "empty"
        ? []
        : new Response(JSON.stringify({ error: `${arr} lookup unavailable` }), { status: 502 })
    if (path.startsWith("/api/requests/details?"))
      return { status: "unavailable", reason: "TMDB application credential unavailable" }
    if (path.startsWith("/api/requests/title?"))
      return {
        mediaServers: [{ connectionId: "silo", name: "Silo", kind: "silo", status: "present", inLibrary: true }],
      }
  })
  router.history.push(kind === "movie" ? "/movie/17431" : "/tv/1234")
  await router.load()
  expect(await screen.findByRole("heading", { name: "Current status" })).toBeTruthy()
  expect(await screen.findByText("In library", { exact: true })).toBeTruthy()
  expect(
    await screen.findByText(
      outcome === "failed" ? `${arr} lookup unavailable` : `No matching title returned by ${arr}.`,
      { exact: true }
    )
  ).toBeTruthy()
  expect(
    requests.some(
      request =>
        request.path.startsWith("/api/requests/title?") &&
        new URL(request.path, "http://localhost").searchParams.get("identity") === identity
    )
  ).toBe(true)
})

test.each(["monitored", "pending", "failed"] as const)(
  "collection dialog shows ordered parts and %s monitoring result",
  async monitoring => {
    const connection = { ...savedConnection, name: "Movie room" }
    const collection = { tmdbId: 10, name: "The Signal Collection" }
    const parts = [
      { tmdbId: 17431, title: "Moon", year: 2009, posterUrl: "/moon.jpg", managed: false },
      { tmdbId: 2, title: "Second signal", year: 2016, posterUrl: "", managed: true },
      { tmdbId: 3, title: "Future signal", year: 0, posterUrl: "", managed: false },
    ]
    const records = [
      { id: "first", tmdbId: 17431, movie: popupMovie, state: "accepted", problem: "" },
      {
        id: "third",
        tmdbId: 3,
        movie: monitoring === "failed" ? null : { ...popupMovie, tmdbId: 3, title: "Future signal" },
        state: "failed",
        problem: "Profile rejected",
      },
    ].map(record => ({
      ...record,
      ownerId: "owner",
      connectionId: connection.id,
      qualityProfileId: 4,
      rootFolderPath: "/movies",
      createdAt: "2026-12-05T00:00:00Z",
      updatedAt: "2026-12-05T00:00:00Z",
    }))
    let accepted = false
    const { router, requests } = serve((path, init) => {
      if (path === "/api/requests" && init?.method === "POST") accepted = true
      if (path === "/api/connections") return [connection]
      if (path === "/api/requests")
        return init?.method === "POST"
          ? {
              collection: {
                ...collection,
                monitoring,
                problem: monitoring === "failed" ? "Monitoring rejected" : undefined,
                tagFailures: monitoring === "monitored" ? [2] : undefined,
              },
              requests: records,
            }
          : []
      if (path.startsWith("/api/requests/search?")) return [popupMovie]
      if (path === "/api/requests/preview")
        return {
          ...popupPreview,
          collection,
          parts: parts.map(({ tmdbId }) => ({
            tmdbId,
            managed: accepted && tmdbId !== 3 && !!JSON.parse(String(init?.body)).live,
            originalLanguage: "en",
            connectionId: connection.id,
            reason: "English films",
          })),
        }
      if (path.startsWith("/api/requests/title?")) return {}
      if (path.startsWith("/api/requests/details?"))
        return { status: "available", tmdbId: 17431, title: "Moon", genres: [], collection }
      if (path.startsWith("/api/requests/collection?")) return { ...collection, posterUrl: "", monitored: true, parts }
    })
    router.history.push("/movie/17431")
    await router.load()
    expect(await screen.findByText("Part of The Signal Collection")).toBeTruthy()
    fireEvent.click(await screen.findByRole("button", { name: /^Request( options)?$/ }))
    const dialog = within(await screen.findByRole("dialog", { name: "Request Moon" }))
    expect(await dialog.findByRole("radio", { name: "This movie" })).toHaveProperty("checked", true)
    fireEvent.click(await dialog.findByRole("radio", { name: collection.name }))
    const list = within(await dialog.findByRole("region", { name: "Collection movies" }))
    expect(list.getAllByRole("listitem").map(item => item.textContent)).toEqual(
      parts.map(part => expect.stringContaining(part.title))
    )
    expect(list.getByText("2016")).toBeTruthy()
    expect(list.getAllByText("English films")).toHaveLength(3)
    expect(list.getByText(`In ${connection.name}`)).toBeTruthy()
    expect(
      list.getByText(`${connection.name} already monitors this collection and adds future movies automatically.`)
    ).toBeTruthy()
    const listReads = () =>
      requests.filter(request => request.path === "/api/requests?identity=tmdb%3A17431" && request.method === "GET")
        .length
    const readsBefore = listReads()
    fireEvent.click(await dialog.findByRole("button", { name: "Request 2 movies and monitor collection" }))
    const results = within(await dialog.findByRole("region", { name: "Collection request results" }))
    expect(results.getByText("Profile rejected")).toBeTruthy()
    expect(await results.findByRole("link", { name: "Future signal" })).toBeTruthy()
    if (monitoring === "monitored") {
      expect(
        await results.findByText(
          `Could not apply tags to Second signal. Check that the movie is still in ${connection.name} before retrying.`
        )
      ).toBeTruthy()
    }
    await dialog.findByRole("button", { name: "Retry collection" })
    expect(dialog.getByText(/Retry checks the whole collection.*accepted request on this server/)).toBeTruthy()
    expect(dialog.getByRole("combobox", { name: "Quality profile" }).matches(":disabled")).toBe(false)
    expect(results.getAllByRole("link")).toHaveLength(2)
    expect(results.queryByText(/Radarr/)).toBeNull()
    expect(
      results.getByText(
        monitoring === "monitored"
          ? `${connection.name} is monitoring this collection and will add future movies.`
          : monitoring === "pending"
            ? /monitoring is pending/
            : "Monitoring rejected"
      )
    ).toBeTruthy()
    expect(requests.find(request => request.path === "/api/requests" && request.method === "POST")?.body).toEqual({
      connectionId: connection.id,
      tmdbId: 17431,
      collectionId: 10,
      routeToken: "reviewed",
    })
    await waitFor(() => expect(listReads()).toBeGreaterThan(readsBefore))
    expect(dialog.getAllByText(`In ${connection.name}`)).toHaveLength(2)
  }
)

async function openCollectionDialog(
  mode: "monitored" | "pending" | "unavailable" | "failed" | "loading" | "details failed",
  records: unknown[] = []
) {
  const collection = { tmdbId: 10, name: "The Signal Collection" }
  const fixture = serve((path, init) => {
    if (path === "/api/connections") return [savedConnection]
    if (path === "/api/requests")
      return init?.method === "POST"
        ? {
            collection: { ...collection, monitoring: mode },
            requests: records,
          }
        : []
    if (path.startsWith("/api/requests/search?")) return [popupMovie]
    if (path === "/api/requests/preview")
      return mode === "details failed"
        ? { ...popupPreview, detailsProblem: "TMDB details unavailable" }
        : { ...popupPreview, collection }
    if (path.startsWith("/api/requests/title?")) return {}
    if (path.startsWith("/api/requests/details?")) {
      if (mode === "details failed") return new Response("", { status: 502 })
      return { status: "available", tmdbId: 17431, title: "Moon", genres: [], collection }
    }
    if (path.startsWith("/api/requests/collection?")) {
      if (mode === "failed") return new Response("", { status: 502 })
      if (mode === "unavailable") return { status: "unavailable", reason: "TMDB collection unavailable" }
      return {
        ...collection,
        posterUrl: "",
        monitored: false,
        parts: [{ tmdbId: 17431, title: "Moon", year: 2009, posterUrl: "", managed: true }],
      }
    }
  })
  if (mode === "loading") {
    const fetch = globalThis.fetch
    vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) =>
      String(input).startsWith("/api/requests/collection?") ? new Promise<Response>(() => {}) : fetch(input, init)
    )
  }
  fixture.router.history.push("/movie/17431")
  await fixture.router.load()
  fireEvent.click(await screen.findByRole("button", { name: /^Request( options)?$/ }))
  const dialog = within(await screen.findByRole("dialog", { name: "Request Moon" }))
  await dialog.findByRole("button", { name: "Request movie" })
  return { ...fixture, dialog }
}

test.each(["loading", "failed", "unavailable"] as const)(
  "collection %s does not imply missing settings or offer monitoring",
  async mode => {
    const { dialog } = await openCollectionDialog(mode)
    fireEvent.click(dialog.getByRole("radio", { name: "The Signal Collection" }))
    expect(await dialog.findByRole("button", { name: "Collection unavailable" })).toHaveProperty("disabled", true)
    expect(dialog.queryByText("Choose settings before requesting.")).toBeNull()
    expect(dialog.queryByRole("button", { name: "Monitor collection" })).toBeNull()
    await waitFor(() => expect(dialog.getByRole("radio", { name: "This movie" }).matches(":disabled")).toBe(false))
    fireEvent.click(dialog.getByRole("radio", { name: "This movie" }))
    expect(dialog.getByRole("button", { name: "Request movie" })).toHaveProperty("disabled", false)
  }
)

test("a failed request for the managed seed movie offers a collection retry by title", async () => {
  const { dialog } = await openCollectionDialog("monitored", [
    { ...savedMovie, tmdbId: 17431, title: "", movie: null, state: "failed", problem: "Could not apply tags" },
  ])
  fireEvent.click(dialog.getByRole("radio", { name: "The Signal Collection" }))
  fireEvent.click(await dialog.findByRole("button", { name: "Monitor collection" }))
  const results = within(await dialog.findByRole("region", { name: "Collection request results" }))
  expect(await results.findByRole("link", { name: "Moon" })).toBeTruthy()
  expect(results.getByText("Could not apply tags")).toBeTruthy()
  await waitFor(() => expect(dialog.getByRole("button", { name: "Retry collection" }).matches(":disabled")).toBe(false))
})

test.each(["monitored", "pending"] as const)(
  "collection %s locks accepted settings and shows completion",
  async mode => {
    const { dialog } = await openCollectionDialog(mode)
    fireEvent.click(dialog.getByRole("radio", { name: "The Signal Collection" }))
    fireEvent.click(await dialog.findByRole("button", { name: "Monitor collection" }))
    const button = await dialog.findByRole("button", {
      name: mode === "monitored" ? "Collection monitored" : "Monitoring pending",
    })
    expect(button).toHaveProperty("disabled", true)
    expect(dialog.getByRole("combobox", { name: "Quality profile" }).matches(":disabled")).toBe(true)
    const choice = within(dialog.getByRole("group", { name: "What to request" }))
    expect(choice.getByRole("radio", { name: "The Signal Collection · 1 movie" })).toBeTruthy()
  }
)

test("a request link shows that request on the artist page, and the switcher shows the others", async () => {
  const lidarr = { ...savedConnection, id: "lidarr/one", kind: "lidarr", name: "Lidarr" }
  const release = {
    ...savedMovie,
    id: "release",
    kind: "release",
    title: "Discovery",
    state: "failed",
    artistMbid: "artist-mbid",
    releaseGroupId: "release-group",
    connectionId: lidarr.id,
    rootFolderPath: "/music/discovery",
    problem: "Lidarr rejected this release",
    progressProblems: ["Lidarr rejected this release", "Album files are incomplete"],
    movie: undefined,
    tmdbId: undefined,
    arrStatus: undefined,
    arrUrl: "https://lidarr.example/album/release-group",
    mediaServers: undefined,
    posterUrl: "https://art.example/discovery.jpg",
  }
  const monitor = {
    ...release,
    id: "monitor",
    kind: "artist",
    title: "Daft Punk",
    state: "accepted",
    releaseGroupId: undefined,
    rootFolderPath: "/music/daft-punk",
    problem: "",
    progressProblems: undefined,
    arrUrl: "https://lidarr.example/artist/artist-mbid",
    posterUrl: undefined,
  }
  const { router } = serve(path =>
    path === "/api/connections"
      ? [lidarr]
      : path === "/api/requests"
        ? [release, monitor]
        : path.startsWith("/api/requests/search?")
          ? {
              artists: [
                {
                  id: 7,
                  foreignArtistId: "artist-mbid",
                  artistName: "Daft Punk",
                  monitored: true,
                  arrUrl: "https://lidarr.example/artist/artist-mbid",
                  libraryStatus: { status: "Unknown", servers: [] },
                },
              ],
            }
          : path.startsWith("/api/requests/options?")
            ? popupOptions
            : path === "/api/titles/artist/artist-mbid/watch"
              ? { plays: 0, shortPlays: 0, lastPlayedAt: null, viewers: [], units: [] }
              : path === "/api/titles/artist/artist-mbid/refresh"
                ? { rows: [], events: [] }
                : undefined
  )
  router.history.push("/artist/artist-mbid?connectionId=lidarr%2Fone&requestId=release")
  await router.load()
  const block = await screen.findByRole("region", { name: "Request" })
  expect(block.textContent).toContain("Discovery")
  expect(block.textContent).toContain("/music/discovery")
  expect(within(block).getByRole("img", { name: "Discovery poster" }).getAttribute("src")).toMatch(
    /^\/api\/music-art\/album\/release-group\?/
  )
  expect((await screen.findByRole("img", { name: "Daft Punk poster" })).getAttribute("src")).toBe(
    `/api/music-art/artist/artist-mbid?name=Daft+Punk&sources=${encodeURIComponent(browserSources)}`
  )
  expect(block.textContent).toContain("Lidarr did not monitor this release.")
  expect(block.textContent).not.toContain("monitored.")
  expect(
    within(block)
      .getAllByRole("alert")
      .map(alert => alert.textContent)
  ).toEqual(["Lidarr rejected this release", "Album files are incomplete"])
  expect(within(block).getByRole("link", { name: "Open release in Lidarr" }).getAttribute("href")).toBe(
    "https://lidarr.example/album/release-group"
  )
  expect(within(block).getByRole("link", { name: "Change defaults" }).getAttribute("href")).toBe(
    "/connections?edit=lidarr%2Fone"
  )
  const switcher = within(block).getByRole("navigation", { name: "Requests for this artist" })
  expect(within(switcher).getByRole("link", { name: "Discovery" }).getAttribute("aria-current")).toBe("page")
  fireEvent.click(within(switcher).getByRole("link", { name: "Artist" }))
  await waitFor(() => expect(block.textContent).toContain("/music/daft-punk"))
  expect(block.textContent).toContain("Artist monitored.")
  expect(within(block).queryByRole("alert")).toBeNull()
})

test("a failed or waiting artist request never says the artist is monitored", async () => {
  const lidarr = { ...savedConnection, id: "lidarr/one", kind: "lidarr", name: "Lidarr" }
  for (const [state, copy] of [
    ["failed", "Lidarr did not monitor this artist."],
    ["waiting", "Waiting for Lidarr to monitor this artist."],
  ] as const) {
    const record = {
      ...savedMovie,
      id: state,
      kind: "artist",
      title: "Daft Punk",
      state,
      artistMbid: "artist-mbid",
      connectionId: lidarr.id,
      problem: "Lidarr refused monitoring",
      movie: undefined,
      tmdbId: undefined,
    }
    const { router } = serve(path =>
      path === "/api/connections"
        ? [lidarr]
        : path === "/api/requests"
          ? [record]
          : path.startsWith("/api/requests/search?")
            ? { artists: [] }
            : path.startsWith("/api/requests/options?")
              ? popupOptions
              : path.startsWith("/api/titles/artist/")
                ? path.endsWith("/watch")
                  ? { plays: 0, shortPlays: 0, lastPlayedAt: null, viewers: [], units: [] }
                  : { rows: [], events: [] }
                : undefined
    )
    router.history.push(`/artist/artist-mbid?requestId=${state}`)
    await router.load()
    const block = await screen.findByRole("region", { name: "Request" })
    expect(block.textContent).toContain(copy)
    expect(block.textContent).not.toContain("Artist monitored")
    cleanup()
  }
})

test("an old Requests link that fails to load stays on Requests with a notice and can retry", async () => {
  let answer: unknown = new Response(JSON.stringify({ error: "Request store unavailable" }), { status: 503 })
  const { router } = serve(path =>
    path === "/api/requests/moon"
      ? answer
      : path === "/api/requests"
        ? []
        : path === "/api/connections"
          ? []
          : path.startsWith("/api/") && !path.startsWith("/api/auth")
            ? new Response(null, { status: 503 })
            : undefined
  )
  router.history.push("/requests?requestId=moon")
  await router.load()
  const notice = await screen.findByText("The linked request did not load.")
  expect(router.state.location.href).toBe("/requests?requestId=moon")
  answer = savedMovie
  fireEvent.click(within(notice.closest("[role=alert]") as HTMLElement).getByRole("button", { name: "Try again" }))
  await waitFor(() => expect(router.state.location.href).toBe("/movie/17431?connectionId=radarr%2Fone&requestId=moon"))
})

test("TMDB details failure in the request dialog can retry while the movie can still be requested", async () => {
  const { dialog, requests } = await openCollectionDialog("details failed")
  const retry = await dialog.findByRole("button", { name: "Try again" })
  const before = requests.filter(request => request.path === "/api/requests/preview").length
  fireEvent.click(retry)
  await waitFor(() =>
    expect(requests.filter(request => request.path === "/api/requests/preview").length).toBeGreaterThan(before)
  )
  await waitFor(() => expect(dialog.getByRole("button", { name: "Request movie" })).toHaveProperty("disabled", false))
})

test("Activity finds events beyond the first page and returns to the full list", async () => {
  const items = Array.from({ length: 41 }, (_, n) => ({ ...activity.items[0], id: String(n), title: `Movie ${n + 1}` }))
  const { router } = serve(path => (path.startsWith("/api/ui/activity?") ? { ...activity, items } : undefined))
  const events = within(await screen.findByRole("region", { name: "Activity events" }))
  expect(events.queryByText("Movie 41")).toBeNull()
  fireEvent.click(events.getAllByRole("button", { name: "Next" })[0])
  await events.findByText("Movie 41")
  expect(router.state.location.search).toMatchObject({ page: 2 })
  fireEvent.change(events.getByRole("searchbox"), { target: { value: "movie 11" } })
  fireEvent.click(events.getByRole("button", { name: "Find" }))
  await events.findByText("Movie 11")
  expect(events.getAllByRole("article")).toHaveLength(1)
  fireEvent.click(events.getByRole("link", { name: "Clear filters" }))
  await events.findByText("Movie 1")
  expect(events.getAllByRole("article")).toHaveLength(40)
})
test("Adjacent matching imports expand within each page and keep each server log addressable", async () => {
  const items = Array.from({ length: 42 }, (_, i) => ({
    ...activity.items[0],
    id: String(i),
    detail: "Import",
    state: "Confirmed",
    note: "",
    serverId: i % 2 ? "plex" : "silo",
    server: i % 2 ? "Plex" : "Silo",
  }))
  items[2].occurredAt = "2026-11-05T10:19:59Z"
  items[3].note = "Different outcome"
  items[4].titleRef = { kind: "movie", tmdbId: 1 }
  const { requests } = serve(path =>
    path.startsWith("/api/ui/activity?")
      ? { ...activity, items }
      : path.endsWith("/events")
        ? { title: "Arrival", detail: "Import", events: [] }
        : undefined
  )
  const toggle = await screen.findByRole("button", { name: "Show 35 events for Arrival" })
  expect(screen.getByText(/42 events/)).toBeTruthy()
  expect(screen.getAllByRole("button", { name: "Event log for Arrival" })).toHaveLength(3)
  fireEvent.click(toggle)
  expect(toggle.getAttribute("aria-expanded")).toBe("true")
  const logs = screen.getAllByRole("button", { name: /Event log for Arrival,/ })
  expect(logs).toHaveLength(35)
  fireEvent.click(logs[1])
  await screen.findByRole("dialog", { name: "Event log" })
  await waitFor(() => expect(requests.some(r => r.path === "/api/activity/6/events")).toBe(true))
  fireEvent.click(screen.getByRole("button", { name: "Close" }))
  fireEvent.click(toggle)
  expect(toggle.getAttribute("aria-expanded")).toBe("false")
  fireEvent.click(screen.getAllByRole("button", { name: "Next" })[0])
  await waitFor(() => expect(screen.getAllByRole("combobox", { name: "Page" })[0]).toHaveProperty("value", "2"))
  const last = await screen.findByRole("button", { name: "Show 2 events for Arrival" })
  fireEvent.click(last)
  expect(screen.getAllByRole("button", { name: /Event log for Arrival,/ })).toHaveLength(2)
})

test("Unknown owner pages offer navigation back to Home", async () => {
  const { router } = serve()
  router.history.push("/missing-page")
  await router.load()
  expect(await screen.findByRole("heading", { name: "Page not found" })).toBeTruthy()
  expect(screen.getByRole("link", { name: "Return home" }).getAttribute("href")).toBe("/")
})

test.each(["sidebar", "account"])(
  "owner navigation retains live updates and closes them on %s sign-out",
  async control => {
    const close = vi.fn()
    const subscriptions: string[] = []
    vi.stubGlobal(
      "EventSource",
      class extends EventTarget {
        constructor(url: string) {
          super()
          subscriptions.push(url)
        }
        close = close
      }
    )
    let signedOut = false
    const afterLogout: string[] = []
    const { router } = serve(path => {
      if (signedOut && path.startsWith("/api/")) afterLogout.push(path)
      if (path === "/api/auth/sign-out") {
        signedOut = true
        return {}
      }
      if (path === "/auth/status")
        return {
          authenticated: !signedOut,
          setupRequired: false,
          groups: signedOut ? undefined : workspaceGroups,
        }
    })
    await screen.findByRole("heading", { name: "Activity" })
    await act(async () => {
      await router.navigate({ to: "/" })
    })
    await screen.findByRole("heading", { name: "Home" })
    await act(async () => {
      await router.navigate({ to: "/mismatches" })
    })
    await screen.findByRole("heading", { name: "Mismatches" })
    expect(subscriptions).toEqual(["/api/events"])
    expect(close).not.toHaveBeenCalled()
    if (control === "account") {
      await act(async () => {
        await router.navigate({ to: "/account" })
      })
      await screen.findByRole("heading", { name: "Account" })
    }
    const buttons = await screen.findAllByRole("button", { name: "Sign out" })
    expect(buttons).toHaveLength(control === "sidebar" ? 1 : 2)
    fireEvent.click(buttons[buttons.length - 1])
    await waitFor(() => expect(close).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(router.state.location.pathname).toBe("/sign-in"))
    expect(afterLogout).toEqual([])
    expect(subscriptions).toHaveLength(1)
  }
)

test("a session reset disconnects the restored owner view before clearing its cache", async () => {
  const { queryClient } = serve()
  await screen.findByRole("heading", { name: "Activity" })
  const reset = vi.fn(() => {
    const connected = queryClient
      .getQueryCache()
      .getAll()
      .some(query => query.getObserversCount() > 0)
    queryClient.clear()
    return connected
  })
  const stop = watchSessionChanges(reset)
  try {
    act(() => {
      window.dispatchEvent(Object.assign(new Event("pageshow"), { persisted: true }))
    })
    expect(reset).toHaveReturnedWith(false)
    expect(screen.queryByRole("heading", { name: "Activity" })).toBeNull()
  } finally {
    stop()
  }
})

test("an owner response without groups starts no workspace reads", async () => {
  let available = false
  const { requests } = serve(path =>
    path === "/auth/status" && !available ? { setupRequired: false, authenticated: true } : undefined
  )
  await screen.findByRole("button", { name: "Settings unavailable. Reload" })
  expect(requests.map(request => request.path)).toEqual(["/auth/status"])
  available = true
  fireEvent(window, new Event("online"))
  await screen.findByRole("heading", { name: "Activity" })
})

test("Search cannot reuse a pending status to reopen Discover after TMDB is removed", async () => {
  let release!: () => void
  const pending = new Promise<void>(resolve => {
    release = resolve
  })
  let statusReads = 0
  const { requests, router } = serve(async path => {
    if (path === "/auth/status") {
      if (++statusReads === 2) await pending
      return Response.json(
        { authenticated: true, setupRequired: false, groups: radarr(true) },
        {
          headers: { "Curatebrr-Sources": "selected,tmdbApi,tmdbImages" },
        }
      )
    }
    if (path === "/api/groups") return Response.json(radarr(false), { headers: { "Curatebrr-Sources": "selected" } })
    if (path === "/api/discover") return { status: "available", rows: [] }
    if (path === "/api/connections") return []
  }, "/discover")
  const discoverReads = () => requests.filter(request => request.path === "/api/discover")
  await waitFor(() => expect(discoverReads()).toHaveLength(1))
  const reload = router.invalidate()
  await waitFor(() => expect(statusReads).toBe(2))
  fireEvent(window, new Event("visibilitychange"))
  await waitFor(() => expect(router.state.location.pathname).toBe("/search"))
  release()
  await reload
  await screen.findByRole("heading", { name: "Search", level: 1 })
  expect(discoverReads()).toHaveLength(1)
  expect(screen.queryByRole("link", { name: "Discover" })).toBeNull()
  expect(outsideSources().image("https://image.tmdb.org/t/p/w500/old.jpg")).toBeUndefined()
})

test("Activity recovers a terminal stream on return, leaves native reconnect alone and suspends on pagehide", async () => {
  const sources = mockLiveUpdates()
  let groups = workspaceGroups
  let title = "Arrival"
  const { requests } = serve(path => {
    if (path === "/api/groups") return Response.json(groups, { headers: { "Curatebrr-Sources": browserSources } })
    if (path.startsWith("/api/ui/activity?")) return { ...activity, items: [{ ...activity.items[0], title }] }
  })
  const groupReads = () => requests.filter(r => r.path === "/api/groups").length
  await screen.findByRole("heading", { name: "Activity" })
  await act(async () => {
    sources[0].close()
    sources[0].onerror?.()
  })
  expect(sources).toHaveLength(1)
  groups = { ...workspaceGroups, version: "saved-again" }
  fireEvent(document, new Event("visibilitychange"))
  await waitFor(() => expect(sources).toHaveLength(2))
  const recovered = sources[1]
  await act(async () => {
    recovered.onopen?.()
    recovered.onmessage?.()
  })
  await screen.findByText("Arrival")
  title = "Moon"
  await act(async () => recovered.onmessage?.())
  await screen.findByText("Moon")
  await act(async () => {
    recovered.onerror?.()
    window.dispatchEvent(new Event("online"))
  })
  await act(async () => {
    recovered.onopen?.()
    recovered.onmessage?.()
    document.dispatchEvent(new Event("visibilitychange"))
  })
  expect(sources).toHaveLength(2)
  const before = groupReads()
  fireEvent(window, new PageTransitionEvent("pagehide", { persisted: true }))
  expect(recovered.readyState).toBe(2)
  recovered.onerror?.()
  expect(groupReads()).toBe(before)
  fireEvent(window, new PageTransitionEvent("pageshow", { persisted: true }))
  await waitFor(() => expect(sources).toHaveLength(3))
  expect(sources.filter(s => s.readyState !== 2)).toHaveLength(1)
})

test("a settings change cannot restart the paused movie list while replacing source permissions", async () => {
  const paused = radarr(false)
  paused.resolved.groups.requests.state = "off"
  paused.resolved.groups.playback.state = "ready"
  paused.resolved.groups.playback.options.recording = "off"
  const { requests } = serve(path => {
    if (path === "/auth/status") return { authenticated: true, setupRequired: false, groups: radarr(true) }
    if (path === "/api/groups") return Response.json(paused, { headers: { "Curatebrr-Sources": "selected" } })
    if (path === "/api/requests" || path === "/api/connections") return []
    if (path.startsWith("/api/requests/details")) return { status: "available", title: "Moon", tmdbId: 42, genres: [] }
  }, "/movie/42")
  await screen.findByRole("heading", { name: "Moon" })
  const lists = () => requests.filter(r => r.path === "/api/requests?identity=tmdb%3A42")
  expect(lists()).toHaveLength(1)
  fireEvent(document, new Event("visibilitychange"))
  await screen.findByRole("heading", { name: "Movie · TMDB 42" })
  expect(lists()).toHaveLength(1)
})

test("navigation during a return check still replaces a terminal stream", async () => {
  const sources = mockLiveUpdates()
  let release!: () => void
  const delayed = new Promise<void>(resolve => {
    release = resolve
  })
  let checks = 0
  const { router, requests } = serve(async path => {
    if (path !== "/api/groups") return
    if (++checks === 2) await delayed
    return Response.json(workspaceGroups, { headers: { "Curatebrr-Sources": browserSources } })
  })
  await screen.findByRole("heading", { name: "Activity" })
  await act(async () => {
    sources[0].close()
    sources[0].onerror?.()
  })
  fireEvent(document, new Event("visibilitychange"))
  expect(checks).toBe(2)
  await act(async () => router.navigate({ to: "/mismatches" }))
  await screen.findByRole("heading", { name: "Mismatches" })
  await act(async () => release())
  expect(sources.filter(feed => feed.readyState !== 2)).toHaveLength(1)
  await act(async () => {
    sources[1].onopen?.()
    sources[1].onmessage?.()
  })
  const reads = () => requests.filter(r => r.path === "/api/mismatches").length
  const before = reads()
  await act(async () => sources[1].onmessage?.())
  expect(reads()).toBe(before + 1)
})

test.each([
  { name: "navigation alone", order: [0], afterFirst: 1 },
  { name: "reconnect answers first", order: [0, 1], afterFirst: 0 },
  { name: "groups answers first", order: [1, 0], afterFirst: 1 },
])("native reconnect catches up once after navigation ($name)", async ({ order, afterFirst }) => {
  const sources = mockLiveUpdates()
  const checks: (() => void)[] = []
  const { router, requests } = serve(path => {
    if (path === "/api/groups") return new Promise<void>(resolve => checks.push(resolve))
  })
  await screen.findByRole("heading", { name: "Activity" })
  const feed = sources[0]
  await act(async () => {
    feed.onopen?.()
    feed.onmessage?.()
    feed.onerror?.()
    feed.onopen?.()
    feed.onmessage?.()
  })
  expect(checks).toHaveLength(1)
  await act(async () => router.navigate({ to: "/mismatches" }))
  await screen.findByRole("heading", { name: "Mismatches" })
  if (order.length === 2) feed.dispatchEvent(new Event("groups"))
  expect(checks).toHaveLength(order.length)
  const reads = () => requests.filter(r => r.path === "/api/mismatches").length
  const before = reads()
  await act(async () => feed.onmessage?.())
  expect(reads()).toBe(before)
  await act(async () => checks[order[0]]())
  expect(reads()).toBe(before + afterFirst)
  if (order.length === 2) await act(async () => checks[order[1]]())
  expect(reads()).toBe(before + 1)
  expect(sources).toHaveLength(1)
})

test.each([false, true])(
  "a remote save refreshes Connections once and preserves a draft (editing: %s)",
  async editing => {
    const sources = mockLiveUpdates()
    let broadcast!: () => void
    vi.stubGlobal(
      "BroadcastChannel",
      class {
        onmessage?: () => void
        constructor(channel: string) {
          if (channel.startsWith("curatebrr-groups-")) broadcast = () => this.onmessage?.()
        }
        close() {}
      }
    )
    let name = "Radarr"
    const { requests } = serve(path => {
      const groups = { ...workspaceGroups, version: name }
      if (path === "/auth/status") return { authenticated: true, setupRequired: false, groups }
      if (path === "/api/connections") return [{ ...savedConnection, name }]
      if (path.startsWith("/api/requests/options?")) return arrOptions
      if (path === "/api/groups") return Response.json(groups, { headers: { "Curatebrr-Sources": browserSources } })
    }, "/connections")
    await screen.findByRole("button", { name: "Edit Radarr" })
    const feed = sources[0]
    await act(async () => {
      feed.onopen?.()
      feed.onmessage?.()
    })
    if (editing) {
      fireEvent.click(screen.getByRole("button", { name: "Edit Radarr" }))
      const editor = within(await screen.findByRole("dialog", { name: "Edit Radarr" }))
      fireEvent.change(editor.getByLabelText("Name"), { target: { value: "Unfinished" } })
    }
    const reads = () => requests.filter(r => r.path === "/api/connections").length
    const before = reads()
    name = "Cinema"
    await act(async () => {
      feed.dispatchEvent(new Event("groups"))
    })
    expect(reads()).toBe(before + 1)
    if (editing) {
      const editor = within(screen.getByRole("dialog", { name: "Edit Radarr" }))
      expect(editor.getByLabelText("Name")).toHaveProperty("value", "Unfinished")
      fireEvent.click(editor.getByRole("button", { name: "Cancel" }))
    }
    await screen.findByRole("button", { name: "Edit Cinema" })
    await act(async () => broadcast())
    expect(reads()).toBe(before + 1)
    fireEvent(document, new Event("visibilitychange"))
    await waitFor(() => expect(reads()).toBe(before + 2))
  }
)

test("an initial Connections response cannot undo a newer settings event", async () => {
  const sources = mockLiveUpdates()
  let release!: () => void
  const initial = new Promise<void>(resolve => {
    release = resolve
  })
  let reads = 0
  serve(async path => {
    if (path === "/api/groups")
      return Response.json(
        { ...workspaceGroups, version: "renamed" },
        { headers: { "Curatebrr-Sources": browserSources } }
      )
    if (path !== "/api/connections") return
    if (++reads > 1) return [{ ...savedConnection, name: "Cinema" }]
    await initial
    return [savedConnection]
  }, "/connections")
  await screen.findByRole("heading", { name: "Connections" })
  expect(reads).toBe(1)
  await act(async () => {
    sources[0].dispatchEvent(new Event("groups"))
  })
  await act(async () => release())
  expect(reads).toBe(2)
  await screen.findByRole("button", { name: "Edit Cinema" })
  expect(screen.queryByRole("button", { name: "Edit Radarr" })).toBeNull()
})

test.each(["none", "settings", "list"])(
  "saving waits for the renamed row before another edit (interrupted read: %s)",
  async interrupted => {
    const sources = mockLiveUpdates()
    let settings = 0
    let version = "before"
    let name = "Radarr"
    let reads = 0
    let release!: () => void
    const list = new Promise<void>(resolve => {
      release = resolve
    })
    serve(async (path, init) => {
      if (path === "/auth/status")
        return { authenticated: true, setupRequired: false, groups: { ...workspaceGroups, version } }
      if (path.startsWith("/api/requests/options?")) return arrOptions
      if (path === "/api/connections/radarr%2Fone" && init?.method === "PUT") {
        name = JSON.parse(String(init.body)).name
        version = "saved"
        return { ...savedConnection, name }
      }
      if (path === "/api/groups") {
        if (interrupted === "settings") {
          if (++settings === 1) sources[0].dispatchEvent(new Event("groups"))
          else if (settings === 2) await list
        }
        return Response.json({ ...workspaceGroups, version }, { headers: { "Curatebrr-Sources": browserSources } })
      }
      if (path === "/api/connections") {
        if (++reads > 1) await list
        return [{ ...savedConnection, name }]
      }
    }, "/connections")
    fireEvent.click(await screen.findByRole("button", { name: "Edit Radarr" }))
    const dialog = await screen.findByRole("dialog")
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "Cinema" } })
    fireEvent.click(within(dialog).getByRole("button", { name: "Save connection" }))
    await waitFor(() => expect(reads).toBe(2))
    if (interrupted === "list") {
      version = "newer"
      await act(async () => {
        sources[0].dispatchEvent(new Event("groups"))
      })
    }
    expect(screen.getByRole("dialog")).toBe(dialog)
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toHaveProperty("disabled", true)
    await act(async () => release())
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
    fireEvent.click(screen.getByRole("button", { name: "Edit Cinema" }))
    expect(within(await screen.findByRole("dialog")).getByLabelText("Name")).toHaveProperty("value", "Cinema")
    expect(reads).toBe(interrupted === "list" ? 3 : 2)
  }
)

function serveEditLink() {
  const sources = mockLiveUpdates()
  let groups = workspaceGroups
  let rows = [savedConnection]
  let pending: Promise<Response> | undefined
  const { router, requests, queryClient } = serve(async (path, init) => {
    if (path === "/auth/status") return { authenticated: true, setupRequired: false, groups }
    if (path === "/api/groups") return Response.json(groups, { headers: { "Curatebrr-Sources": browserSources } })
    if (path === "/api/connections") {
      const held = pending
      pending = undefined
      return held ?? rows
    }
    if (path.startsWith("/api/requests/options?")) return arrOptions
    if (path === "/api/connections/radarr%2Fone" && init?.method === "PUT") {
      const { groupVersion, name } = JSON.parse(String(init.body))
      if (groupVersion !== groups.version) return new Response(null, { status: 409 })
      rows = [{ ...savedConnection, name }]
      groups = { ...groups, version: "edited" }
      return rows[0]
    }
  }, "/connections")
  return {
    router,
    queryClient,
    writes: () => requests.filter(r => r.method === "PUT").map(r => r.body),
    holdList() {
      let release!: (response: Response) => void
      pending = new Promise<Response>(resolve => {
        release = resolve
      })
      return (fail = false) => release(fail ? new Response(null, { status: 503 }) : Response.json(rows))
    },
    async changeElsewhere(change: "rename" | "settings" | "pause" | "remove") {
      groups = { ...structuredClone(groups), version: "changed" }
      if (change === "rename") rows = [{ ...savedConnection, name: "Cinema" }]
      if (change === "remove") rows = []
      if (change === "pause") groups.settings.connections[savedConnection.id].paused = true
      await act(async () => {
        sources[0].dispatchEvent(new Event("groups"))
      })
    },
  }
}

test.each(["rename", "settings", "failed read", "pause", "remove"] as const)(
  "a cached connection edit link waits for current rows (%s)",
  async change => {
    const app = serveEditLink()
    await screen.findByRole("button", { name: "Edit Radarr" })
    await act(() => app.router.navigate({ to: "/activity" }))
    await screen.findByRole("heading", { name: "Activity" })
    await app.changeElsewhere(change === "failed read" ? "rename" : change)
    const release = app.holdList()
    await act(() => app.router.navigate({ to: "/connections", search: { edit: savedConnection.id } }))
    await screen.findByText("Loading...")
    expect.soft(screen.queryByRole("dialog")).toBeNull()
    await act(async () => release(change === "failed read"))
    if (change === "failed read") {
      const retry = await screen.findByRole("button", { name: "Try again" })
      expect(screen.queryByRole("dialog")).toBeNull()
      fireEvent.click(retry)
    }
    if (change === "remove") {
      await screen.findByText("No sources connected.")
      expect(screen.queryByRole("dialog")).toBeNull()
      return
    }
    const editor = within(await screen.findByRole("dialog"))
    const name = change === "rename" || change === "failed read" ? "Cinema" : "Radarr"
    expect(editor.getByLabelText("Name")).toHaveProperty("value", name)
    expect(editor.getByLabelText("Pause")).toHaveProperty("checked", change === "pause")
    fireEvent.change(editor.getByLabelText("Name"), { target: { value: "Edited" } })
    fireEvent.click(editor.getByRole("button", { name: "Save connection" }))
    await screen.findByRole("button", { name: "Edit Edited" })
    expect(app.writes()).toEqual([expect.objectContaining({ groupVersion: "changed", name: "Edited" })])
  }
)

test("an open edit link keeps its draft and original version across a remote rename", async () => {
  const app = serveEditLink()
  await screen.findByRole("button", { name: "Edit Radarr" })
  await act(() => app.router.navigate({ to: "/connections", search: { edit: savedConnection.id } }))
  const dialog = await screen.findByRole("dialog")
  const editor = within(dialog)
  fireEvent.change(editor.getByLabelText("Name"), { target: { value: "Draft" } })
  const release = app.holdList()
  await app.changeElsewhere("rename")
  expect(screen.getByRole("dialog")).toBe(dialog)
  await act(async () => release())
  await screen.findByRole("button", { name: "Edit Cinema" })
  expect(within(screen.getByRole("dialog")).getByLabelText("Name")).toHaveProperty("value", "Draft")
  fireEvent.click(editor.getByRole("button", { name: "Save connection" }))
  await editor.findByRole("button", { name: "Reload" })
  expect(app.writes()).toEqual([expect.objectContaining({ groupVersion: "saved", name: "Draft" })])
  expect(screen.getByRole("button", { name: "Edit Cinema" })).toBeTruthy()
})

test("the connection list keeps the settings version from before its response", async () => {
  const app = serveEditLink()
  await screen.findByRole("button", { name: "Edit Radarr" })
  await act(() => app.router.navigate({ to: "/activity" }))
  const release = app.holdList()
  const result = app.queryClient.fetchQuery(connectionRegistry)
  await app.changeElsewhere("settings")
  release()
  expect((await result).version).toBe("saved")
})

test("a remote rename cannot open a stale row with the new settings version", async () => {
  const sources = mockLiveUpdates()
  let release!: () => void
  const delayed = new Promise<void>(resolve => {
    release = resolve
  })
  let name = "Radarr"
  const { requests } = serve(async (path, init) => {
    if (path === "/auth/status")
      return { authenticated: true, setupRequired: false, groups: { ...workspaceGroups, version: name } }
    if (path === "/api/connections/radarr%2Fone" && init?.method === "PUT") {
      name = JSON.parse(String(init.body)).name
      return { ...savedConnection, name }
    }
    if (path === "/api/groups")
      return Response.json({ ...workspaceGroups, version: name }, { headers: { "Curatebrr-Sources": browserSources } })
    if (path === "/api/connections") {
      if (name === "Cinema") await delayed
      return [{ ...savedConnection, name }]
    }
    if (path.startsWith("/api/requests/options?")) return arrOptions
  }, "/connections")
  await screen.findByRole("button", { name: "Edit Radarr" })
  name = "Cinema"
  await act(async () => {
    sources[0].dispatchEvent(new Event("groups"))
  })
  expect(requests.filter(r => r.path === "/api/connections")).toHaveLength(2)
  const old = screen.queryByRole("button", { name: "Edit Radarr" })
  if (old) fireEvent.click(old)
  expect(screen.queryByRole("dialog")).toBeNull()
  await act(async () => release())
  fireEvent.click(await screen.findByRole("button", { name: "Edit Cinema" }))
  const dialog = within(await screen.findByRole("dialog"))
  expect(dialog.getByLabelText("Name")).toHaveProperty("value", "Cinema")
  fireEvent.change(dialog.getByLabelText("Name"), { target: { value: "Cinema edited" } })
  fireEvent.click(dialog.getByRole("button", { name: "Save connection" }))
  await screen.findByRole("button", { name: "Edit Cinema edited" })
  expect(requests.filter(r => r.method === "PUT").map(r => r.body)).toEqual([
    expect.objectContaining({ groupVersion: "Cinema", name: "Cinema edited" }),
  ])
  expect(requests.filter(r => r.path === "/api/connections")).toHaveLength(3)
})

test.each([true, false])("reconnect catches up on streams across a save (save checks first: %s)", async saveFirst => {
  const sources = mockLiveUpdates()
  let name = "Radarr"
  let written!: () => void
  const write = new Promise<void>(resolve => {
    written = resolve
  })
  const checks: (() => void)[] = []
  let hold = false
  const { requests } = serve(async (path, init) => {
    if (path === "/auth/status")
      return { authenticated: true, setupRequired: false, groups: { ...workspaceGroups, version: name } }
    if (path.startsWith("/api/requests/options?")) return arrOptions
    if (path === "/api/connections") return [{ ...savedConnection, name }]
    if (path === "/api/connections/radarr%2Fone" && init?.method === "PUT") {
      name = "Cinema"
      sources[0].dispatchEvent(new Event("groups"))
      await write
      return { ...savedConnection, name }
    }
    if (path === "/api/groups") {
      if (hold) await new Promise<void>(resolve => checks.push(resolve))
      return Response.json({ ...workspaceGroups, version: name }, { headers: { "Curatebrr-Sources": browserSources } })
    }
  }, "/connections")
  fireEvent.click(await screen.findByRole("button", { name: "Edit Radarr" }))
  const feed = sources[0]
  await act(async () => {
    feed.onopen?.()
    feed.onmessage?.()
  })
  const dialog = within(await screen.findByRole("dialog"))
  fireEvent.change(dialog.getByLabelText("Name"), { target: { value: "Cinema" } })
  fireEvent.click(dialog.getByRole("button", { name: "Save connection" }))
  await screen.findByLabelText("Edit Cinema")
  hold = true
  if (saveFirst) await act(async () => written())
  await act(async () => {
    feed.onerror?.()
    feed.onopen?.()
    feed.onmessage?.()
  })
  if (!saveFirst) await act(async () => written())
  expect(checks).toHaveLength(2)
  const reads = () => requests.filter(r => r.path === "/api/streams").length
  const before = reads()
  await act(async () => {
    feed.dispatchEvent(new Event("streams"))
    checks[0]()
  })
  expect(reads()).toBe(before)
  hold = false
  await act(async () => {
    for (const done of checks.slice(1)) done()
  })
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(reads()).toBe(before + 1)
  expect(sources).toHaveLength(1)
})

test.each([200, 503])("a successful save during reconnect gets HTTP %i reading current settings", async status => {
  const sources = mockLiveUpdates()
  const pending: (() => void)[] = []
  let hold = false
  const { requests } = serve(async path => {
    if (path === "/api/connections") return []
    if (path !== "/api/groups" || !hold) return
    if (pending.length < 3) await new Promise<void>(resolve => pending.push(resolve))
    else if (status === 503) return new Response(null, { status })
  }, "/connections")
  fireEvent.click(await screen.findByRole("button", { name: "Manage groups" }))
  const dialog = within(await screen.findByRole("dialog"))
  const feed = sources[0]
  hold = true
  await act(async () => {
    feed.onerror?.()
    feed.onopen?.()
    feed.onmessage?.()
  })
  await act(async () => fireEvent.click(dialog.getByRole("button", { name: "Save changes" })))
  await act(async () => pending[0]())
  await act(async () => {
    feed.dispatchEvent(new Event("groups"))
  })
  await act(async () => pending[1]())
  await act(async () => pending[2]())
  if (status === 503) {
    expect((await screen.findByRole("alert")).textContent).toContain("Could not load group settings")
    expect(dialog.getByRole("button", { name: "Reload" })).toBeTruthy()
  } else await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(requests.filter(r => r.method === "PUT")).toHaveLength(1)
})

test.each([
  { name: "no save" },
  { name: "a successful save", status: 200 },
  { name: "navigation before the save succeeds", status: 200, navigate: true },
  { name: "a conflict", status: 409, error: "Settings changed elsewhere" },
  { name: "an outage", status: 503, error: "Could not load group settings" },
  { name: "a longer outage", status: 503, error: "Could not load group settings", unavailable: true },
  { name: "overlapping settings reads", status: 409, error: "Settings changed elsewhere", overlap: true },
  { name: "events during an outage", status: 409, error: "Settings changed elsewhere", events: true },
  { name: "a pause during an outage", status: 503, error: "Could not load group settings", events: true, paused: true },
  { name: "navigation after an outage", status: 503, unavailable: true, navigate: true },
  { name: "navigation before the save fails", status: 409, navigate: true },
  { name: "a groups event before failure and navigation", status: 409, navigate: true, lateRead: true },
  { name: "a manual retry before navigation", status: 503, navigate: true, lateRead: true, retry: true },
  {
    name: "a new stream after navigation recovers settings",
    status: 409,
    navigate: true,
    lateRead: true,
    newStream: true,
  },
  { name: "Playback paused elsewhere", status: 409, error: "Settings changed elsewhere", paused: true },
])("Playing catches up on reconnect with $name", async scenario => {
  const { status, error, paused, unavailable, navigate, events, overlap, lateRead, retry } = scenario
  const sources = mockLiveUpdates()
  const pending: (() => void)[] = []
  let reconnecting = false
  let count = 1
  let outage = unavailable || events || overlap
  const { requests, router } = serve(async (path, init) => {
    if (path === "/api/connections") return []
    if (!reconnecting) return
    if (path === "/api/streams") return { items: [], servers: [], count }
    if (path !== "/api/groups") return
    if (init?.method === "PUT") {
      await new Promise<void>(resolve => pending.push(resolve))
      if (status !== 200) return new Response(null, { status })
    } else if (!pending.length || lateRead) {
      await new Promise<void>(resolve => pending.push(resolve))
    } else if (outage) {
      if (overlap && pending.length === 2) await new Promise<void>(resolve => pending.push(resolve))
      return new Response(null, { status: 503 })
    } else if (paused) {
      const current = structuredClone(workspaceGroups)
      current.resolved.groups.playback.state = "off"
      return Response.json(current, { headers: { "Curatebrr-Sources": browserSources } })
    }
  }, "/connections")
  fireEvent.click(await screen.findByRole("button", { name: "Manage groups" }))
  const dialog = within(await screen.findByRole("dialog"))
  const feed = sources[0]
  const streams = () => requests.filter(r => r.path === "/api/streams").length
  await act(async () => {
    feed.onopen?.()
    feed.onmessage?.()
  })
  const before = streams()
  reconnecting = true
  await act(async () => {
    feed.onerror?.()
    feed.onopen?.()
    feed.onmessage?.()
  })
  if (status) await act(async () => fireEvent.click(dialog.getByRole("button", { name: "Save changes" })))
  await act(async () => {
    feed.dispatchEvent(new Event("streams"))
    pending[0]()
  })
  if (status) {
    expect(streams()).toBe(before)
    if (lateRead && !retry)
      await act(async () => {
        feed.dispatchEvent(new Event("groups"))
      })
    if (navigate && !outage && !lateRead) await act(async () => router.navigate({ to: "/activity" }))
    await act(async () => pending[1]())
  }
  if (lateRead) {
    await dialog.findByRole("alert")
    expect(dialog.getByRole("button", { name: "Reload" })).toBeTruthy()
    if (retry) {
      await act(async () => {
        window.dispatchEvent(new Event("online"))
      })
      await act(async () => fireEvent.click(dialog.getByRole("button", { name: "Save changes" })))
      await act(async () => pending[3]())
    }
    expect(streams()).toBe(before)
    await act(async () => router.navigate({ to: "/activity" }))
    expect(streams()).toBe(before + 1)
    if (scenario.newStream) {
      count = 2
      await act(async () => {
        feed.dispatchEvent(new Event("streams"))
      })
      await screen.findByRole("link", { name: "Playing, 2 streams now" })
    }
    await act(async () => pending[2]())
    if (retry) await act(async () => pending[4]())
  }
  if (outage) {
    await dialog.findByRole("alert")
    if (overlap) {
      await act(async () => {
        feed.dispatchEvent(new Event("groups"))
      })
      await act(async () => pending[2]())
      expect(screen.getByRole("dialog")).toBeTruthy()
    }
    if (events) {
      await act(async () => feed.onmessage?.())
      await act(async () => {
        feed.dispatchEvent(new Event("streams"))
      })
      expect(screen.getByRole("dialog")).toBeTruthy()
      expect(dialog.getByRole("button", { name: "Reload" })).toBeTruthy()
    }
    expect(streams()).toBe(before)
    outage = false
    if (navigate) await act(async () => router.navigate({ to: "/activity" }))
    else
      await act(async () => {
        feed.dispatchEvent(new Event(events ? "streams" : "groups"))
      })
  }
  if (error) {
    expect((await dialog.findByRole("alert")).textContent).toContain(error)
    expect(dialog.getByRole("button", { name: "Reload" })).toBeTruthy()
  }
  expect(requests.filter(r => r.method === "PUT")).toHaveLength(retry ? 2 : status ? 1 : 0)
  expect(streams() - before).toBe(paused ? 0 : scenario.newStream ? 2 : 1)
  if (status === 200 || navigate) await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  else fireEvent.click(dialog.getByRole("button", { name: "Cancel" }))
  if (paused) expect(screen.queryByRole("link", { name: /^Playing/ })).toBeNull()
  else
    await screen.findByRole("link", { name: scenario.newStream ? "Playing, 2 streams now" : "Playing, 1 stream now" })
})
