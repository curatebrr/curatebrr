import { ownerGroups } from "@/test/groups"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router"
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { createAppRouter } from "@/router"

afterEach(() => vi.unstubAllGlobals())

const base = {
  id: "silo:silo-1:mara",
  connectionId: "silo-1",
  serverKind: "silo",
  serverName: "Silo",
  viewerId: 7,
  viewerName: "Mara",
  mediaType: "episode",
  tmdbId: null,
  tvdbId: 371980,
  seasonNumber: 2,
  episodeNumber: 7,
  title: "Chikhai Bardo",
  seriesTitle: "Severance",
  state: "playing",
  positionSeconds: 1864,
  durationSeconds: 3082,
  observedAt: new Date().toISOString(),
  startedAt: new Date().toISOString(),
  pausedSeconds: null,
  playMethod: "direct_play",
  player: "Infuse",
  platform: "tvOS",
  clientIp: "192.168.1.20",
  streamLocation: "local",
  recordedBy: "silo",
  artistId: null,
}
const guest = {
  ...base,
  id: "silo:silo-1:guest",
  viewerId: null,
  viewerName: "Guest",
  mediaType: null,
  tvdbId: null,
  seasonNumber: null,
  episodeNumber: null,
  title: "Home video",
  seriesTitle: null,
  state: null,
  positionSeconds: null,
  durationSeconds: null,
  playMethod: null,
  player: null,
  platform: null,
  clientIp: null,
  streamLocation: null,
}
const track = {
  ...base,
  id: "plex:plex-1:7",
  connectionId: "plex-1",
  serverKind: "plex",
  serverName: "Plex",
  viewerName: "Soren",
  mediaType: "track",
  tvdbId: null,
  seasonNumber: null,
  episodeNumber: null,
  title: "Reckoner",
  seriesTitle: "Radiohead",
  playMethod: "transcode",
  streamLocation: "remote",
  pausedSeconds: 12,
  recordedBy: "recorder",
}
const servers = [
  { connectionId: "plex-1", kind: "plex", name: "Plex", available: true, failedAt: null, count: 1 },
  { connectionId: "silo-1", kind: "silo", name: "Silo", available: true, failedAt: null, count: 2 },
]
const play = (id: number, ended: string, extra: object = {}) => ({
  id,
  serverKind: "silo",
  serverId: "silo",
  nativeId: String(id),
  source: "silo",
  viewerId: 7,
  viewerName: "Mara",
  mediaType: "movie",
  tmdbId: 693134,
  tvdbId: null,
  seasonNumber: null,
  episodeNumber: null,
  title: "Dune: Part Two",
  seriesTitle: null,
  startedAt: new Date(Date.parse(ended) - 3_600_000).toISOString(),
  endedAt: ended,
  watchedSeconds: 3700,
  pausedSeconds: 580,
  durationSeconds: 9960,
  endPositionSeconds: 3760,
  completed: false,
  playMethod: "transcode",
  player: "Infuse",
  platform: "iOS",
  clientIp: "203.0.113.24",
  streamLocation: "remote",
  artistId: null,
  ...extra,
})

// A list route answers its items, or what a function returns, such as a failed or late response.
type ListRoute = unknown[] | (() => Promise<Response>)
const listed = (route: ListRoute) => (typeof route === "function" ? route() : { items: route })
const failed = async () => new Response("{}", { status: 500 })

function serve(
  path: string,
  streams: unknown | (() => unknown),
  plays: (query: URLSearchParams) => unknown,
  viewers: ListRoute = [{ id: 7, name: "Mara", serverKind: "silo", personId: null }],
  people: ListRoute = []
) {
  const requests: string[] = []
  const sources: EventTarget[] = []
  vi.stubGlobal(
    "EventSource",
    class extends EventTarget {
      static readonly CLOSED = 2
      onopen: (() => void) | null = null
      onerror: (() => void) | null = null
      onmessage: (() => void) | null = null
      constructor() {
        super()
        sources.push(this)
      }
      close() {}
    }
  )
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      requests.push(url)
      const [route, search] = url.split("?")
      const data =
        route === "/auth/status"
          ? { setupRequired: false, authenticated: true, groups: ownerGroups({ "silo-1": "silo", "plex-1": "plex" }) }
          : route === "/api/auth/me"
            ? { username: "owner" }
            : route === "/api/servers"
              ? { items: [] }
              : route === "/api/mismatches"
                ? { items: [], lastCompare: null, unanswered: [] }
                : route === "/api/connections"
                  ? []
                  : route === "/api/viewers"
                    ? await listed(viewers)
                    : route === "/api/people"
                      ? await listed(people)
                      : route === "/api/streams"
                        ? typeof streams === "function"
                          ? streams()
                          : streams
                        : route === "/api/plays"
                          ? plays(new URLSearchParams(search))
                          : undefined
      if (data === undefined) throw new Error(`Unexpected request ${url}`)
      if (data instanceof Response) return data
      return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } })
    })
  )
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const router = createAppRouter(createMemoryHistory({ initialEntries: [path] }), queryClient)
  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return { requests, router, sources }
}

const noPlays = () => ({ items: [], nextCursor: null, total: 0, shortPlays: 0, days: [] })

test("streams print Unknown for unreported fields and count live in the sidebar", async () => {
  serve("/watching", { items: [base, guest, track], servers, count: 3 }, noPlays)
  await screen.findByRole("heading", { name: "Playing", level: 1 })
  const section = within(await screen.findByRole("region", { name: /Streaming now/ }))
  await section.findByText("3 streams · 1 transcoding · 1 remote")
  expect(section.getByRole("link", { name: "Severance" }).getAttribute("href")).toBe("/tv/371980")
  expect(section.getByText("S2 · E7 · Chikhai Bardo")).toBeTruthy()
  expect(section.getByRole("button", { name: "Open stream details for Reckoner, Soren" })).toBeTruthy()
  expect(section.getByText("Radiohead")).toBeTruthy()
  for (const text of ["State unknown", "Play method unknown", "Player unknown", "Platform unknown", "Location unknown"])
    expect(section.getByText(text)).toBeTruthy()
  expect(section.getByText("Unknown / Unknown")).toBeTruthy()
  expect(section.queryByText(/^0:00/)).toBeNull()
  expect(screen.getByRole("link", { name: "Playing, 3 streams now" })).toBeTruthy()
})

test("a track links to its artist only when Lidarr knows the artist", async () => {
  const linked = { ...track, id: "plex:plex-1:8", artistId: "a74b1b7f-71a5-4011-9441-d0b5e4122711" }
  const unlinked = { ...track, id: "plex:plex-1:9", seriesTitle: "Unknown Band", title: "Demo", artistId: null }
  serve("/watching", { items: [linked, unlinked], servers, count: 2 }, noPlays)
  const section = within(await screen.findByRole("region", { name: /Streaming now/ }))
  expect((await section.findByRole("link", { name: "Radiohead" })).getAttribute("href")).toBe(
    "/artist/a74b1b7f-71a5-4011-9441-d0b5e4122711"
  )
  expect(section.getByText("Unknown Band")).toBeTruthy()
  expect(section.queryByRole("link", { name: "Unknown Band" })).toBeNull()
})

test("a media server that does not answer is a notice, not zero streams", async () => {
  serve(
    "/watching",
    {
      items: [track],
      servers: [servers[0], { ...servers[1], available: false, failedAt: "2026-12-05T21:14:00Z", count: null }],
      count: null,
    },
    noPlays
  )
  await screen.findByText(/Silo did not answer at .*Its streams are missing until it does\. Plex streams still show\./)
  expect(screen.getByText("1 stream on Plex")).toBeTruthy()
  expect(screen.getByRole("link", { name: "Playing, stream count unknown" })).toBeTruthy()
  expect(screen.queryByText(/Nothing is playing/)).toBeNull()
})

test("a stream list that cannot be read is an unknown count, not zero", async () => {
  serve(
    "/watching",
    () => {
      throw new Error("down")
    },
    noPlays
  )
  await screen.findByText("Streams could not be read.")
  expect(screen.getByRole("link", { name: "Playing, stream count unknown" })).toBeTruthy()
})

test("nothing playing is a quiet line, not a zero count", async () => {
  serve("/watching", { items: [], servers, count: 0 }, noPlays)
  await screen.findByText("Nothing is playing on Plex or Silo. Streams show here as they start.")
  expect(screen.getByRole("heading", { name: "Streaming now" })).toBeTruthy()
  expect(screen.queryByText(/0 streams/)).toBeNull()
})

test("no media server asks for a connection instead of reporting nothing playing", async () => {
  serve("/watching", { items: [], servers: [], count: 0 }, noPlays)
  await screen.findByText("Connect a media server to see what is playing")
  expect(screen.getByRole("link", { name: "Open Connections" }).getAttribute("href")).toBe("/connections")
  expect(screen.queryByText(/Nothing is playing/)).toBeNull()
})

test("a stream opens its detail and Plays by viewer filters History", async () => {
  const { requests, router } = serve("/watching", { items: [base, track], servers, count: 2 }, noPlays)
  fireEvent.click(await screen.findByRole("button", { name: "Open stream details for Reckoner, Soren" }))
  const detail = within(await screen.findByRole("complementary", { name: "Stream: Reckoner" }))
  expect(detail.getByText("12s")).toBeTruthy()
  expect(detail.getByText("curatebrr Plex recorder")).toBeTruthy()
  expect(router.state.location.search).toMatchObject({ stream: "plex:plex-1:7" })
  fireEvent.click(detail.getByRole("button", { name: "Plays by Soren" }))
  await waitFor(() => expect(router.state.location.search).toMatchObject({ viewer: 7 }))
  await waitFor(() => expect(requests.some(url => url.startsWith("/api/plays?viewer=7"))).toBe(true))
  expect(screen.queryByRole("complementary", { name: "Stream: Reckoner" })).toBeNull()
})

test("an artist filter names the artist, and the count line names the filters a phone folds away", async () => {
  const mbid = "a74b1b7f-71a5-4011-9441-d0b5e4122711"
  const reckoner = play(3, new Date().toISOString(), {
    mediaType: "track",
    tmdbId: null,
    title: "Reckoner",
    seriesTitle: "Radiohead",
    artistId: mbid,
  })
  serve(`/watching?title=artist:${mbid}&viewer=7&server=silo&type=track`, { items: [], servers, count: 0 }, () => ({
    items: [reckoner],
    nextCursor: null,
    total: 1,
    shortPlays: 0,
    days: [],
  }))
  const history = within(await screen.findByRole("region", { name: /^History/ }))
  expect(await history.findByText("Only Radiohead")).toBeTruthy()
  expect(history.getByRole("button", { name: "Open play of Reckoner by Mara" })).toBeTruthy()
  expect(history.getByRole("link", { name: "Radiohead" }).getAttribute("href")).toBe(`/artist/${mbid}`)
  await waitFor(() => {
    const count = history.getByRole("status").textContent
    for (const part of ["1 play", "Mara", "Silo", "Music", "Last 30 days", "Newest first"])
      expect(count).toContain(part)
  })
})

test("History groups by day, shows the result, and mirrors filters into the request", async () => {
  const today = new Date()
  today.setHours(20, 0, 0, 0)
  const watched = play(2, today.toISOString(), { completed: true, watchedSeconds: 9960, endPositionSeconds: 9960 })
  const stopped = play(1, new Date(today.getTime() - 3_600_000).toISOString())
  const { requests, router } = serve("/watching?title=movie:693134", { items: [], servers, count: 0 }, query =>
    query.get("q") === "nothing"
      ? { items: [], nextCursor: null, total: 0, shortPlays: 4, days: [] }
      : {
          items: [watched, stopped],
          nextCursor: null,
          total: 2,
          shortPlays: 4,
          days: [
            {
              date: `${today.getFullYear()}-${String(today.getMonth() + 1).padStart(2, "0")}-${String(today.getDate()).padStart(2, "0")}`,
              plays: 2,
              watchedSeconds: 13660,
              unknownWatched: 0,
            },
          ],
        }
  )
  const history = within(await screen.findByRole("region", { name: /^History/ }))
  await history.findByRole("heading", { name: /^Today · / })
  expect(history.getByText("2 plays · 3h 47m")).toBeTruthy()
  expect(history.getByText("Completed")).toBeTruthy()
  expect(history.getByText("Stopped at 38%")).toBeTruthy()
  expect(history.getByText("Only Dune: Part Two")).toBeTruthy()
  expect(history.getAllByText("4 hidden").length).toBeGreaterThan(0)
  const first = requests.find(url => url.startsWith("/api/plays?"))
  expect(first).toContain("title=movie%3A693134")
  expect(first).toContain("from=")
  expect(first).not.toContain("short=")
  fireEvent.click(history.getAllByRole("button", { name: "Open play of Dune: Part Two by Mara" })[0])
  expect(history.getByText("Silo playback history")).toBeTruthy()
  expect(history.getByText("Play duration").nextElementSibling?.textContent).toBe("2h 46m")
  expect(history.getByText("2:46:00 of 2:46:00 (100%)"), "a stop position never reads as a time of day").toBeTruthy()
  expect(history.getByText("203.0.113.24")).toBeTruthy()
  const term = history.getByLabelText("Search titles")
  term.focus()
  fireEvent.change(term, { target: { value: "nothing" } })
  await history.findByText("No plays match these filters")
  expect(document.activeElement).toBe(term)
  expect(history.getByText("4 short video plays are hidden. Music is never hidden.")).toBeTruthy()
  expect(router.state.location.search).toMatchObject({ q: "nothing", title: "movie:693134" })
  fireEvent.click(history.getByRole("button", { name: "Show short plays" }))
  await waitFor(() => expect(requests.at(-1)).toContain("short=show"))
  fireEvent.click(await history.findByRole("button", { name: "Clear filters" }))
  await waitFor(() => expect(router.state.location.search).toEqual({ short: true }))
})

test("a streams event refreshes streams without a reload, and a lost connection says when", async () => {
  let items = [base]
  const { requests, sources } = serve("/watching", () => ({ items, servers, count: items.length }), noPlays)
  await screen.findByRole("link", { name: "Severance" })
  const reads = () => requests.filter(url => url === "/api/streams").length
  const before = reads()
  items = [{ ...base, state: "paused" }]
  act(() => {
    for (const source of sources) {
      ;(source as unknown as { onopen: () => void }).onopen()
      source.dispatchEvent(new Event("streams"))
    }
  })
  await waitFor(() => expect(reads()).toBeGreaterThan(before))
  await screen.findByText("Paused")
  act(() => {
    for (const source of sources) (source as unknown as { onerror: () => void }).onerror()
  })
  await screen.findByText(/Live updates lost at .*These streams may have changed/)
  expect(screen.getByRole("button", { name: "Reload now" })).toBeTruthy()
})

test("History filters by a person the owner joined, and Plays by a joined viewer reads its person", async () => {
  const mara = [
    { id: 7, name: "Mara", serverKind: "silo", personId: 3 },
    { id: 8, name: "Mara", serverKind: "plex", personId: 3 },
  ]
  const { requests, router } = serve(
    "/watching",
    { items: [], servers, count: 0 },
    () => ({ items: [play(1, new Date().toISOString())], nextCursor: null, total: 1, shortPlays: 0, days: [] }),
    [...mara, { id: 9, name: "Guest", serverKind: "plex", personId: null }],
    [{ id: 3, name: "Mara", viewers: mara }]
  )
  const history = within(await screen.findByRole("region", { name: /^History/ }))
  const filter = history.getAllByLabelText("User or person")[0]
  await waitFor(() =>
    expect(
      within(filter)
        .getAllByRole("option")
        .map(option => option.textContent)
    ).toEqual(["All users", "Guest", "Mara"])
  )
  fireEvent.click(history.getByRole("button", { name: "Open play of Dune: Part Two by Mara" }))
  fireEvent.click(history.getByRole("button", { name: "Plays by Mara" }))
  await waitFor(() => expect(router.state.location.search).toMatchObject({ person: 3 }))
  expect(router.state.location.search).not.toHaveProperty("viewer")
  await waitFor(() => expect(requests.some(url => url.startsWith("/api/plays?person=3"))).toBe(true))
  fireEvent.change(history.getAllByLabelText("User or person")[0], { target: { value: "viewer:9" } })
  await waitFor(() => expect(router.state.location.search).toMatchObject({ viewer: 9 }))
  expect(router.state.location.search).not.toHaveProperty("person")
})

test("History keeps a linked viewer selected while people load and after they arrive", async () => {
  const mara = [
    { id: 7, name: "Mara", serverKind: "silo", personId: 3 },
    { id: 8, name: "Mara", serverKind: "plex", personId: 3 },
  ]
  let finish!: (response: Response) => void
  const pending = new Promise<Response>(resolve => {
    finish = resolve
  })
  const { router } = serve("/watching?viewer=7", { items: [], servers, count: 0 }, noPlays, mara, () => pending)
  const history = within(await screen.findByRole("region", { name: /^History/ }))
  const filter = history.getAllByLabelText<HTMLSelectElement>("User or person")[0]
  expect(filter.disabled).toBe(true)
  expect(filter.value).toBe("viewer:7")
  finish(Response.json({ items: [{ id: 3, name: "Mara", viewers: mara }] }))
  await waitFor(() => expect(filter.disabled).toBe(false))
  expect(filter.value).toBe("viewer:7")
  expect(Array.from(filter.options, option => option.value).sort()).toEqual(["", "person:3", "viewer:7"])
  expect(router.state.location.search).toMatchObject({ viewer: 7 })
})

test("Plays by waits for the viewers, and a failed read never counts as no person", async () => {
  const mara = [
    { id: 7, name: "Mara", serverKind: "silo", personId: 3 },
    { id: 8, name: "Mara", serverKind: "plex", personId: 3 },
  ]
  const answers: ((response: Response) => void)[] = []
  const { router } = serve(
    "/watching",
    { items: [], servers, count: 0 },
    () => ({ items: [play(1, new Date().toISOString())], nextCursor: null, total: 1, shortPlays: 0, days: [] }),
    () => new Promise<Response>(resolve => answers.push(resolve)),
    [{ id: 3, name: "Mara", viewers: mara }]
  )
  const history = within(await screen.findByRole("region", { name: /^History/ }))
  fireEvent.click(await history.findByRole("button", { name: "Open play of Dune: Part Two by Mara" }))
  fireEvent.click(history.getByRole("button", { name: "Plays by Mara" }))
  await waitFor(() => expect(answers.length).toBeGreaterThan(0))
  answers.shift()?.(await failed())
  const notice = await screen.findByRole("alert")
  expect(notice.textContent).toBe("Users could not be read. Retry")
  const filter = history.getAllByLabelText<HTMLSelectElement>("User or person")[0]
  expect(filter.disabled).toBe(false)
  expect(Array.from(filter.options, option => option.value)).toEqual(["", "person:3"])
  expect(router.state.location.search).not.toHaveProperty("viewer")
  expect(router.state.location.search).not.toHaveProperty("person")

  fireEvent.click(history.getByRole("button", { name: "Plays by Mara" }))
  await waitFor(() => expect(answers.length).toBeGreaterThan(0))
  answers.shift()?.(new Response(JSON.stringify({ items: mara })))
  await waitFor(() => expect(router.state.location.search).toMatchObject({ person: 3 }))
  expect(router.state.location.search).not.toHaveProperty("viewer")
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull())
})

test.each(["", "history-heading"])("Back and Escape focus the stream card from #%s", async hash => {
  const { router } = serve("/mismatches", { items: [track], servers, count: 1 }, noPlays)
  await router.navigate({ to: "/watching", search: { type: "track" }, hash })
  const button = await screen.findByRole("button", { name: "Open stream details for Reckoner, Soren" })
  for (const close of ["back", "escape"]) {
    fireEvent.click(button)
    await screen.findByRole("complementary", { name: "Stream: Reckoner" })
    if (close === "back") router.history.back()
    else fireEvent.keyDown(document, { key: "Escape" })
    await waitFor(() => expect(document.activeElement).toBe(button))
    expect(router.state.location.search).toMatchObject({ type: "track" })
    expect(router.state.location.search.stream).toBeUndefined()
  }
  router.history.back()
  await waitFor(() => expect(router.state.location.pathname).toBe("/mismatches"))
})

test("closing a stream opened by URL keeps the filtered Playing page", async () => {
  const { router } = serve("/mismatches", { items: [track], servers, count: 1 }, noPlays)
  await router.navigate({ to: "/watching", search: { stream: track.id, type: "track" } })
  fireEvent.click(await screen.findByRole("button", { name: "Close stream details" }))
  await waitFor(() => expect(router.state.location.search.stream).toBeUndefined())
  expect(router.state.location.pathname).toBe("/watching")
  expect(router.state.location.search).toMatchObject({ type: "track" })
})

test("closing a stream keeps filters changed while it was open", async () => {
  const { router } = serve("/watching", { items: [track], servers, count: 1 }, noPlays)
  fireEvent.click(await screen.findByRole("button", { name: "Open stream details for Reckoner, Soren" }))
  const close = await screen.findByRole("button", { name: "Close stream details" })
  fireEvent.change(screen.getAllByLabelText("Media type")[0], { target: { value: "track" } })
  await waitFor(() => expect(router.state.location.search).toMatchObject({ type: "track", stream: track.id }))
  fireEvent.click(close)
  await waitFor(() => expect(router.state.location.search.stream).toBeUndefined())
  expect(router.state.location.search).toMatchObject({ type: "track" })
})

test("a recorder completion below 90% distinguishes listening time from final position", async () => {
  const track = play(4, new Date().toISOString(), {
    mediaType: "track",
    tmdbId: null,
    source: "recorder",
    serverKind: "plex",
    completed: true,
    watchedSeconds: 114.293,
    endPositionSeconds: 173.891,
    durationSeconds: 316.506,
  })
  serve("/watching", { items: [], servers, count: 0 }, () => ({
    items: [track],
    nextCursor: null,
    total: 1,
    shortPlays: 0,
    days: [],
  }))
  const history = within(await screen.findByRole("region", { name: /^History/ }))
  expect(await history.findByText("Ended at 55%")).toBeTruthy()
  expect(history.getByText(/Plex recorder marked this play complete/)).toBeTruthy()
  expect(history.getAllByText("1m 54s played").length).toBeGreaterThan(0)
  expect(history.getAllByText("5m 17s runtime").length).toBeGreaterThan(0)
})

test("History jumps and date changes keep the row, and Escape closes only the focused play", async () => {
  const { router } = serve("/watching?type=movie", { items: [track], servers, count: 1 }, () => ({
    ...noPlays(),
    items: [play(1, new Date().toISOString())],
    total: 1,
  }))
  fireEvent.click(await screen.findByRole("button", { name: "Open stream details for Reckoner, Soren" }))
  const row = await screen.findByRole("button", { name: "Open play of Dune: Part Two by Mara" })
  fireEvent.click(row)
  await waitFor(() => expect(row.getAttribute("aria-expanded")).toBe("true"))
  for (const name of ["Open play history", "History ↓"]) {
    fireEvent.click(screen.getByRole("link", { name }))
    await waitFor(() => expect(router.state.location.hash).toBe("history-heading"))
    expect(router.state.location.search).toMatchObject({ type: "movie", stream: track.id })
    expect(router.state.location.state.expandedPlay).toBe(1)
  }
  fireEvent.change(screen.getAllByLabelText("Dates")[0], { target: { value: "all" } })
  await waitFor(() => expect(router.state.location.search.range).toBe("all"))
  expect(router.state.location.state.expandedPlay).toBe(1)
  const close = await screen.findByRole("button", { name: "Close play of Dune: Part Two by Mara" })
  close.focus()
  fireEvent.keyDown(close, { key: "Escape" })
  await waitFor(() => expect(router.state.location.state.expandedPlay).toBeUndefined())
  expect(router.state.location.search.stream).toBe(track.id)
})

test.each([true, false])(
  "a vanished stream clears selection without interrupting History (server answering %s)",
  async available => {
    let present = true
    const { router, sources } = serve(
      "/watching?type=track",
      () => ({
        items: present ? [track, base] : [base],
        servers: [
          { ...servers[0], available: present || available, count: present ? 1 : available ? 0 : null },
          servers[1],
        ],
        count: present ? 2 : available ? 1 : null,
      }),
      noPlays
    )
    fireEvent.click(await screen.findByRole("button", { name: /Open stream details for Reckoner/ }))
    const detail = await screen.findByRole("complementary", { name: "Stream: Reckoner" })
    await waitFor(() => expect(document.activeElement).toBe(detail))
    const field = screen.getByRole("searchbox", { name: "Search titles" })
    if (!available) field.focus()
    present = false
    const refresh = () =>
      act(() => {
        for (const source of sources) source.dispatchEvent(new Event("streams"))
      })
    refresh()
    await waitFor(() => expect(router.state.location.search.stream).toBeUndefined())
    expect(router.state.location.search.type).toBe("track")
    const notice = await screen.findByText(available ? /no longer listed/ : /status is unknown/)
    expect(document.activeElement).toBe(available ? notice.closest('[role="status"]') : field)
    present = true
    refresh()
    await screen.findByRole("button", { name: /Open stream details for Reckoner/ })
    expect(screen.queryByRole("complementary", { name: "Stream: Reckoner" })).toBeNull()
    const restored = await screen.findByText("Reckoner is listed again in current streams.")
    expect(screen.queryByText(/no longer listed|status is unknown/)).toBeNull()
    expect(document.activeElement).toBe(available ? restored.closest('[role="status"]') : field)
    fireEvent.click(screen.getByRole("button", { name: "Dismiss" }))
    expect(restored.isConnected).toBe(false)
  }
)

test.each(["header", "search"])("dismissing a lost stream keeps focus on Streaming now after History %s", async via => {
  let present = true
  const { router, sources } = serve(
    "/watching",
    () => ({
      items: present ? [track, base] : [base],
      servers: [{ ...servers[0], count: present ? 1 : 0 }, servers[1]],
      count: present ? 2 : 1,
    }),
    noPlays
  )
  fireEvent.click(await screen.findByRole("button", { name: /Open stream details for Reckoner/ }))
  await screen.findByRole("complementary", { name: "Stream: Reckoner" })
  if (via === "header") {
    fireEvent.click(screen.getByRole("link", { name: "Open play history" }))
    await waitFor(() => expect(document.activeElement?.id).toBe("history-heading"))
    expect(router.state.location.search.stream).toBe(track.id)
  }
  present = false
  act(() => {
    for (const source of sources) source.dispatchEvent(new Event("streams"))
  })
  const dismiss = await screen.findByRole("button", { name: "Dismiss" })
  if (via === "search") {
    const field = screen.getByRole("searchbox", { name: "Search titles" })
    field.focus()
    fireEvent.change(field, { target: { value: "Korn" } })
    await waitFor(() => expect(router.state.location.search.q).toBe("Korn"))
  }
  expect(router.state.location.hash).toBe("history-heading")
  dismiss.focus()
  fireEvent.click(dismiss)
  expect(document.activeElement?.id).toBe("streaming-now")
  expect(router.state.location.hash).toBe("history-heading")
  expect(router.state.location.search.q).toBe(via === "search" ? "Korn" : undefined)
})
