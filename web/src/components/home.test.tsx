import { ownerGroups } from "@/test/groups"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router"
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { applySources } from "@/lib/outside-sources"
import { createAppRouter } from "@/router"

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
})

const stream = {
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
  clientIp: null,
  streamLocation: "local",
  recordedBy: "silo",
  artistId: null,
}
const plexStream = {
  ...stream,
  id: "plex:plex-1:7",
  connectionId: "plex-1",
  serverKind: "plex",
  serverName: "Plex",
  viewerName: "Soren",
  mediaType: "track",
  tvdbId: null,
  seasonNumber: null,
  episodeNumber: null,
  title: "Weird Fishes/Arpeggi",
  seriesTitle: "Radiohead",
  playMethod: "transcode",
  streamLocation: "remote",
  recordedBy: "recorder",
}
const guest = {
  ...stream,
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
  streamLocation: null,
}
const servers = [
  { connectionId: "plex-1", kind: "plex", name: "Plex", available: true, failedAt: null, count: 1 },
  { connectionId: "silo-1", kind: "silo", name: "Silo", available: true, failedAt: null, count: 1 },
]
const count = (plays: number, watchedSeconds: number | null, unknownWatched = 0) => ({
  plays,
  watchedSeconds,
  unknownWatched,
})
const zero = count(0, 0)
const stats = (period: string, extra: object = {}) => ({
  period,
  from: null,
  groupBy: "day",
  show: "plays",
  splitBy: "none",
  groupOptions: [],
  splitOptions: [],
  plays: period === "7d" ? 96 : 412,
  watchedSeconds: period === "7d" ? 255_600 : 1_144_800,
  unknownWatched: 0,
  viewers: 4,
  peak: null,
  lastPlayAt: "2026-12-10T20:05:00Z",
  chart: { series: [], buckets: [] },
  hours: Array.from({ length: 24 }, () => zero),
  weekdays: Array.from({ length: 7 }, () => zero),
  platforms: [],
  playMethods: [],
  leaderboards: { played: {}, popular: {}, libraries: [] },
  topTitles: [
    period === "7d"
      ? {
          mediaType: "episode",
          tmdbId: null,
          tvdbId: 371980,
          name: "Severance",
          artistId: null,
          people: 1,
          ...count(14, 40_000),
        }
      : {
          mediaType: "episode",
          tmdbId: null,
          tvdbId: 353546,
          name: "Bluey",
          artistId: null,
          people: 1,
          ...count(61, 70_000),
        },
  ],
  topViewers: [
    { key: "viewer:7", name: "Mara", serverKind: "silo", ...count(120, period === "7d" ? 111_600 : 435_600) },
  ],
  ...extra,
})
const play = (id: number, extra: object = {}) => ({
  id,
  serverKind: "silo",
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
  artistId: null,
  startedAt: "2026-12-04T19:00:00Z",
  endedAt: "2026-12-04T20:05:00Z",
  watchedSeconds: 3700,
  pausedSeconds: 0,
  durationSeconds: 9960,
  endPositionSeconds: 3785,
  completed: false,
  playMethod: "direct_play",
  player: "Infuse",
  platform: "tvOS",
  clientIp: null,
  streamLocation: "local",
  ...extra,
})
const plays = [
  play(1, {
    mediaType: "episode",
    tmdbId: null,
    tvdbId: 371980,
    title: "Chikhai Bardo",
    seriesTitle: "Severance",
    completed: true,
  }),
  play(2),
  play(3, {
    mediaType: null,
    tmdbId: null,
    title: "Home video, Christmas 2009",
    endPositionSeconds: null,
    durationSeconds: null,
    completed: null,
    viewerName: "Theo",
  }),
]
const card = (tmdbId: number, kind: "movie" | "tv", title: string, extra: object = {}) => ({
  tmdbId,
  kind,
  title,
  overview: "",
  managedBy: [],
  targets: [{ connectionId: kind === "movie" ? "radarr-1" : "sonarr-1" }],
  ...extra,
})
const artist = {
  id: 1,
  foreignArtistId: "a74b1b7f-71a5-4011-9441-d0b5e4122711",
  artistName: "Radiohead",
  monitored: true,
}
const discovery = {
  status: "available",
  rows: [
    {
      name: "Trending movies",
      status: "available",
      cards: [
        card(1233413, "movie", "Sinners", { managedBy: [{ connectionId: "radarr-1", name: "Movies 4K" }] }),
        card(2, "movie", "F1"),
      ],
    },
    {
      name: "Trending TV",
      status: "available",
      cards: [card(95396, "tv", "Severance", { tvdbId: 371980 }), card(4, "tv", "Pluribus")],
    },
    { name: "Upcoming movies", status: "available", cards: [card(5, "movie", "Not on Home")] },
    {
      name: "Upcoming albums",
      status: "available",
      cards: [],
      albums: [
        { id: 9, connectionId: "lidarr-1", title: "Double Infinity", releaseDate: "2026-12-06T00:00:00Z", artist },
      ],
    },
  ],
}
const ok = (data: unknown) => new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } })
const failed = () => ok({ error: "Unavailable" })

type Route = (query: URLSearchParams) => unknown
type Routes = { added?: Route; streams?: Route; stats?: Route; plays?: Route; discover?: Route }
const defaults: Required<Routes> = {
  added: () => ({ items: [], unavailable: [] }),
  streams: () => ({ items: [stream, plexStream], servers, count: 2 }),
  stats: query => stats(query.get("period") ?? "30d"),
  plays: () => ({ items: plays, nextCursor: null, total: 3, shortPlays: 0, days: [] }),
  discover: () => discovery,
}
const never = () => new Promise<Response>(() => {})

function serve(routes: Routes = {}, options: { fail?: (keyof Routes)[]; hang?: (keyof Routes)[] } = {}) {
  const requests: string[] = []
  applySources("selected,library,remotePosters,tvdbImages")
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
  const merged = { ...defaults, ...routes }
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      requests.push(url)
      const [route, search] = url.split("?")
      const query = new URLSearchParams(search)
      const home: Record<string, keyof Routes> = {
        "/api/streams": "streams",
        "/api/recently-added": "added",
        "/api/stats/watch": "stats",
        "/api/plays": "plays",
        "/api/discover": "discover",
      }
      const key = home[route]
      if (key && options.hang?.includes(key)) return never()
      if (key && options.fail?.includes(key)) return new Response(failed().body, { status: 500 })
      if (key) return ok(merged[key](query))
      const groups = ownerGroups({
        "silo-1": "silo",
        "plex-1": "plex",
        "radarr-1": "radarr",
        "sonarr-1": "sonarr",
        "lidarr-1": "lidarr",
      })
      const data =
        route === "/api/groups"
          ? groups
          : route === "/auth/status"
            ? { setupRequired: false, authenticated: true, groups }
            : route === "/api/auth/me"
              ? { username: "owner" }
              : route === "/api/servers"
                ? { items: [] }
                : route === "/api/mismatches"
                  ? { items: [], lastCompare: null, unanswered: [] }
                  : undefined
      if (data === undefined) throw new Error(`Unexpected request ${url}`)
      return ok(data)
    })
  )
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const router = createAppRouter(createMemoryHistory({ initialEntries: ["/"] }), queryClient)
  const view = render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return { requests, router, sources, view, queryClient }
}

const row = async (name: RegExp) => within(await screen.findByRole("region", { name }))

test("Home shows what is playing, the month, new and trending, and recent plays", async () => {
  const { requests, sources } = serve()
  await screen.findByRole("heading", { name: "Home", level: 1 })
  // The live connection's first open must not read the rows a second time.
  act(() => {
    for (const source of sources) (source as unknown as { onopen: () => void }).onopen()
  })
  const now = await row(/^Now playing/)
  await now.findByText("2 streams · 1 transcoding · 1 remote")
  expect(now.getByRole("link", { name: "Severance" }).getAttribute("href")).toBe("/tv/371980")
  expect(now.getByText("S2 · E7 · Chikhai Bardo")).toBeTruthy()
  expect(now.getByText("Transcode", { selector: ".home-stage-tag" })).toBeTruthy()
  expect(now.getByRole("link", { name: "Playing" }).getAttribute("href")).toBe("/watching")

  const watched = await row(/^Plays/)
  expect(await watched.findByText("412")).toBeTruthy()
  expect(watched.getByText("Last 30 days")).toBeTruthy()
  expect(watched.getByRole("button", { name: "Month" }).getAttribute("aria-pressed")).toBe("true")
  expect(watched.getByText("318 h")).toBeTruthy()
  expect(watched.getByRole("link", { name: "Bluey" }).getAttribute("href")).toBe("/tv/353546")
  expect(watched.getByText("61 plays")).toBeTruthy()
  expect(watched.getByText("Mara")).toBeTruthy()
  expect(watched.getByText("121 h")).toBeTruthy()
  expect(watched.getByRole("link", { name: "Play stats" }).getAttribute("href")).toBe("/stats")

  const trending = await row(/^New and trending/)
  const cards = await trending.findAllByRole("heading", { level: 3 })
  expect(cards.map(heading => heading.textContent)).toEqual([
    "Severance",
    "Sinners",
    "Double Infinity",
    "Pluribus",
    "F1",
  ])
  expect(trending.getByRole("link", { name: "Sinners" }).getAttribute("href")).toBe(
    "/movie/1233413?connectionId=radarr-1"
  )
  expect(trending.getByRole("link", { name: "Double Infinity" }).getAttribute("href")).toBe(
    "/artist/a74b1b7f-71a5-4011-9441-d0b5e4122711?connectionId=lidarr-1"
  )
  // A managed card names its connection, as Discover does.
  expect(trending.getByRole("img", { name: "In Movies 4K" })).toBeTruthy()
  expect(trending.getAllByText("TV · Trending")).toHaveLength(2)
  expect(trending.getByText(/^Album · /)).toBeTruthy()
  // Pluribus has no TVDB id yet, so it has nowhere to open.
  expect(trending.queryByRole("link", { name: "Pluribus" })).toBeNull()
  expect(trending.getByRole("link", { name: "More in Discover" }).getAttribute("href")).toBe("/discover")

  const recent = await row(/^Recently played/)
  expect((await recent.findByRole("link", { name: "Severance" })).getAttribute("href")).toBe("/tv/371980")
  // A card names the title, user and day; whether the play finished stays on History.
  expect(recent.queryByText(/^(Completed|Watched)$/)).toBeNull()
  expect(recent.queryByText(/^Stopped at/)).toBeNull()
  expect(recent.queryByText("Unknown")).toBeNull()
  expect(recent.queryByRole("link", { name: "Home video, Christmas 2009" })).toBeNull()
  expect(recent.getByRole("link", { name: "History" }).getAttribute("href")).toBe("/watching#history-heading")

  const source = sources.at(-1) as EventTarget & { onmessage: () => void; onopen: () => void }
  await act(async () => source.onmessage())
  for (const path of ["/api/servers", "/api/mismatches"]) expect(requests.filter(url => url === path)).toHaveLength(1)
  const reads = requests.filter(url => /^\/api\/(streams|stats|plays|discover|recently-added)/.test(url))
  expect(reads.map(url => url.split("?")[0]).sort()).toEqual([
    "/api/discover",
    "/api/plays",
    "/api/recently-added",
    "/api/stats/watch",
    "/api/streams",
  ])
  expect(reads.find(url => url.startsWith("/api/stats/watch"))).toContain("period=30d")
  expect(reads.find(url => url.startsWith("/api/plays"))).toContain("limit=8")

  const catalogReads = () => requests.filter(url => url === "/api/discover").length
  await act(async () => source.onmessage())
  expect(catalogReads()).toBe(2)
  await act(async () => {
    source.onopen()
    source.onmessage()
  })
  expect(catalogReads()).toBe(3)
})

test("loading rows hold skeletons sized like their tiles", async () => {
  const { view } = serve({}, { hang: ["added", "streams", "stats", "plays", "discover"] })
  await screen.findByRole("heading", { name: "Home", level: 1 })
  expect(await screen.findByText("Loading streams")).toBeTruthy()
  expect(screen.getByText("Loading streams").closest('[role="status"]')).toBeTruthy()
  expect(view.container.querySelector(".home-tile")).toBeNull()
  expect(view.container.querySelectorAll(".home-stats .stat.skeleton")).toHaveLength(4)
  expect(view.container.querySelectorAll(".home-card.skeleton")).toHaveLength(24)
})

test("empty rows say so in place", async () => {
  serve({
    streams: () => ({ items: [], servers, count: 0 }),
    stats: query => stats(query.get("period") ?? "30d", { plays: 0, watchedSeconds: 0, topTitles: [], topViewers: [] }),
    plays: () => ({ items: [], nextCursor: null, total: 0, shortPlays: 0, days: [] }),
    discover: () => ({ status: "available", rows: [] }),
  })
  const now = await row(/^Now playing/)
  expect(await now.findByText("Nothing is playing on Plex or Silo.")).toBeTruthy()
  expect(await (await row(/^Plays/)).findByText("No plays in the last 30 days")).toBeTruthy()
  expect(await (await row(/^New and trending/)).findByText("Nothing new or trending to show right now.")).toBeTruthy()
  expect(await (await row(/^Recently played/)).findByText(/^No plays yet\./)).toBeTruthy()
})

const lane = (name: string, reason?: string, extra: object = {}) => ({
  name,
  status: reason ? "unknown" : "available",
  cards: [],
  ...(reason && { reason }),
  ...extra,
})
const tmdbDown = "TMDB discovery unavailable"
const lidarrDown = "Lidarr calendar unavailable for one or more connections; coverage is incomplete"
const noAlbums = "No known releases in the Lidarr calendar window"
const albumsRow = discovery.rows[3]

test.each([
  {
    case: "every lane failed",
    data: {
      status: "unavailable",
      rows: [
        lane("Trending movies", tmdbDown),
        lane("Trending TV", tmdbDown),
        lane("Upcoming movies", tmdbDown),
        lane("Upcoming albums", lidarrDown, { albums: [] }),
      ],
    },
    unavailable: true,
    cards: [],
    notes: [`Trending TV and Trending movies. ${tmdbDown}.`, `Upcoming albums. ${lidarrDown}.`],
  },
  {
    case: "TMDB failed and albums still show",
    data: {
      status: "unavailable",
      rows: [
        lane("Trending movies", tmdbDown),
        lane("Trending TV", tmdbDown),
        lane("Upcoming movies", tmdbDown),
        albumsRow,
      ],
    },
    unavailable: false,
    cards: ["Double Infinity"],
    notes: [`Trending TV and Trending movies. ${tmdbDown}.`],
  },
  {
    case: "the album lane is empty",
    data: {
      status: "available",
      rows: [...discovery.rows.slice(0, 3), { ...albumsRow, albums: [], reason: noAlbums }],
    },
    unavailable: false,
    cards: ["Severance", "Sinners", "Pluribus", "F1"],
    notes: [`Upcoming albums. ${noAlbums}.`],
  },
])("discovery when $case keeps each lane's reason", async ({ data, unavailable, cards, notes }) => {
  serve({ discover: () => data })
  const trending = await row(/^New and trending/)
  const list = await trending.findByRole("list", { name: "Discovery notes" })
  expect(
    within(list)
      .getAllByRole("listitem")
      .map(item => item.textContent)
  ).toEqual(notes)
  expect(trending.queryAllByRole("heading", { level: 3 }).map(heading => heading.textContent)).toEqual(cards)
  expect(trending.queryByText("Nothing new or trending to show right now.")).toBeNull()
  const notice = trending.queryByText(/^Discovery unavailable for movies and TV\./)
  expect(Boolean(notice)).toBe(unavailable)
  if (unavailable) expect(trending.getByRole("link", { name: "Search movies and TV" })).toBeTruthy()
})

test("hours that leave out untimed plays say how many, as Play stats does", async () => {
  serve({
    stats: query =>
      stats(query.get("period") ?? "30d", {
        watchedSeconds: 3_600_000,
        unknownWatched: 4,
        topViewers: [{ key: "viewer:7", name: "Mara", serverKind: "silo", ...count(61, 435_600, 1) }],
      }),
  })
  const watched = await row(/^Plays/)
  await watched.findByText("412")
  expect(watched.getByText("Play duration").parentElement?.textContent).toBe(
    "Play duration1,000 h4 plays without a duration"
  )
  expect(watched.getByText("Top user").parentElement?.textContent).toBe("Top userMara121 h · 1 play without a duration")
})

test("a person the owner joined is the top viewer once", async () => {
  serve({
    stats: query =>
      stats(query.get("period") ?? "30d", {
        topViewers: [
          { key: "person:3", name: "Soren", serverKind: null, ...count(90, 435_600) },
          { key: "viewer:7", name: "Mara", serverKind: "silo", ...count(30, 36_000) },
        ],
      }),
  })
  const watched = await row(/^Plays/)
  await watched.findByText("412")
  expect(watched.getByText("Top user").parentElement?.textContent).toBe("Top userSoren121 h")
  expect(watched.getAllByText("Soren")).toHaveLength(1)
})

test("a ranked artist without an ID offers a music history search", async () => {
  serve({
    stats: query =>
      stats(query.get("period") ?? "30d", {
        topTitles: [
          {
            mediaType: "track",
            tmdbId: null,
            tvdbId: null,
            name: "Radiohead",
            artistId: null,
            people: 1,
            ...count(4, 500),
          },
        ],
      }),
  })
  const area = await row(/^Plays/)
  expect(await area.findByText("Top artist")).toBeTruthy()
  const link = area.getByRole("link", { name: "Search music history for Radiohead" })
  expect(link.textContent).toContain("Search history")
  expect(link.getAttribute("href")).toContain("type=track")
  expect(link.getAttribute("href")).toContain("q=Radiohead")
})

test("unreported values print Unknown, never zero", async () => {
  serve({
    streams: () => ({ items: [guest], servers, count: 1 }),
    stats: query =>
      stats(query.get("period") ?? "30d", {
        watchedSeconds: null,
        topTitles: [
          { mediaType: null, tmdbId: null, tvdbId: null, name: null, artistId: null, people: 1, ...count(3, null, 3) },
        ],
        topViewers: [{ key: "viewer:7", name: "Mara", serverKind: "silo", ...count(3, null, 3) }],
      }),
  })
  const now = await row(/^Now playing/)
  expect(await now.findByText("Unknown / Unknown")).toBeTruthy()
  expect(now.getByText("State unknown")).toBeTruthy()
  const watched = await row(/^Plays/)
  await watched.findByText("412")
  const duration = watched.getByText("Play duration").parentElement
  expect(duration?.textContent).toBe("Play durationUnknown")
  expect(watched.getByText("Unknown title")).toBeTruthy()
  expect(watched.getByText("Top user").parentElement?.textContent).toBe("Top userMaraUnknown")
  expect(watched.queryByText(/^0(\.0)? h$/)).toBeNull()
})

test.each([
  ["streams", /^Now playing/, "Streams could not be read."],
  ["added", /^Recently added/, "Recently added could not be read."],
  ["stats", /^Plays/, "Play stats could not be read."],
  ["discover", /^New and trending/, "Discovery could not be read."],
  ["plays", /^Recently played/, "Recently played could not be read."],
] as const)("a failed %s read marks only its own row", async (key, name, message) => {
  serve({}, { fail: [key] })
  expect(await (await row(name)).findByText(message)).toBeTruthy()
  const notices = await screen.findAllByRole("alert")
  expect(notices.filter(notice => /could not be read/.test(notice.textContent ?? ""))).toHaveLength(1)
  if (key !== "stats") expect(await (await row(/^Plays/)).findByText("412")).toBeTruthy()
  if (key !== "discover")
    expect(await (await row(/^New and trending/)).findByRole("heading", { name: "Sinners" })).toBeTruthy()
  if (key !== "plays")
    expect(await (await row(/^Recently played/)).findByRole("heading", { name: "Severance" })).toBeTruthy()
  if (key !== "streams") expect(await (await row(/^Now playing/)).findByText("Weird Fishes/Arpeggi")).toBeTruthy()
})

test("a media server that does not answer is an amber notice; the other server's tiles still show", async () => {
  serve({
    streams: () => ({
      items: [plexStream],
      servers: [servers[0], { ...servers[1], available: false, failedAt: "2026-12-10T21:14:00Z", count: null }],
      count: null,
    }),
  })
  const now = await row(/^Now playing/)
  expect(await now.findByText("1 stream on Plex")).toBeTruthy()
  expect(now.getByRole("status").textContent).toMatch(
    /^Silo did not answer at .+\. Its streams are missing until it does\. Plex streams still show\. curatebrr asks Silo again in 5 seconds\.$/
  )
  expect(now.getByText("Weird Fishes/Arpeggi")).toBeTruthy()
  expect(now.queryByText(/Nothing is playing/)).toBeNull()
})

test("with no media server, Home offers Connections and keeps discovery", async () => {
  serve({ streams: () => ({ items: [], servers: [], count: 0 }) })
  const now = await row(/^Now playing/)
  expect((await now.findByRole("link", { name: "Open Connections" })).getAttribute("href")).toBe("/connections")
  expect(now.getByText(/Discovery below works without one\./)).toBeTruthy()
  expect(await (await row(/^New and trending/)).findByRole("heading", { name: "Sinners" })).toBeTruthy()
  expect(screen.queryByRole("region", { name: /^Recently added/ })).toBeNull()
  expect(screen.queryByRole("region", { name: /^Plays/ })).toBeNull()
  expect(screen.queryByRole("region", { name: /^Recently played/ })).toBeNull()
})

test("the Week and Month choice is remembered in this browser", async () => {
  const first = serve()
  const watched = await row(/^Plays/)
  await watched.findByText("412")
  fireEvent.click(watched.getByRole("button", { name: "Week" }))
  expect(await watched.findByText("96")).toBeTruthy()
  expect(watched.getByText("Last 7 days")).toBeTruthy()
  expect(watched.getByRole("link", { name: "Severance" }).getAttribute("href")).toBe("/tv/371980")
  expect(watched.getByRole("link", { name: "Play stats" }).getAttribute("href")).toBe("/stats?period=7d")
  expect(first.requests.some(url => url.startsWith("/api/stats/watch") && url.includes("period=7d"))).toBe(true)
  expect(localStorage.getItem("curatebrr.home.period")).toBe("7d")
  first.view.unmount()

  const second = serve()
  const again = await row(/^Plays/)
  expect(await again.findByText("96")).toBeTruthy()
  expect(again.getByRole("button", { name: "Week" }).getAttribute("aria-pressed")).toBe("true")
  expect(second.requests.some(url => url.startsWith("/api/stats/watch") && url.includes("period=30d"))).toBe(false)
})

test("blocked storage keeps Month by default and still switches", async () => {
  vi.stubGlobal("localStorage", {
    getItem: () => {
      throw new DOMException("blocked", "SecurityError")
    },
    setItem: () => {
      throw new DOMException("blocked", "SecurityError")
    },
    clear: () => {},
  })
  serve()
  const watched = await row(/^Plays/)
  expect(await watched.findByText("412")).toBeTruthy()
  expect(watched.getByRole("button", { name: "Month" }).getAttribute("aria-pressed")).toBe("true")
  fireEvent.click(watched.getByRole("button", { name: "Week" }))
  expect(await watched.findByText("96")).toBeTruthy()
  expect(watched.getByRole("button", { name: "Week" }).getAttribute("aria-pressed")).toBe("true")
})

test("a stream appears and ends without a reload, and the ended play joins Recently played", async () => {
  let live: unknown[] = []
  let recent: unknown[] = []
  const { sources } = serve({
    streams: () => ({ items: live, servers, count: live.length }),
    plays: () => ({ items: recent, nextCursor: null, total: recent.length, shortPlays: 0, days: [] }),
  })
  const now = await row(/^Now playing/)
  await now.findByText("Nothing is playing on Plex or Silo.")
  live = [stream]
  act(() => {
    for (const source of sources) source.dispatchEvent(new Event("streams"))
  })
  expect(await now.findByRole("link", { name: "Severance" })).toBeTruthy()
  live = []
  recent = [plays[0]]
  act(() => {
    for (const source of sources) source.dispatchEvent(new Event("streams"))
  })
  await waitFor(() => expect(now.queryByRole("link", { name: "Severance" })).toBeNull())
  expect(await (await row(/^Recently played/)).findByRole("link", { name: "Severance" })).toBeTruthy()
})

test("a recently played track links its artist by name and shows its album cover", async () => {
  const cover = "/api/music-art/album/in-rainbows"
  serve({
    streams: () => ({ items: [{ ...plexStream, posterUrl: cover }], servers, count: 1 }),
    plays: () => ({
      items: [
        play(8, {
          mediaType: "track",
          tmdbId: null,
          title: "Weird Fishes",
          posterUrl: cover,
          seriesTitle: artist.artistName,
          artistId: artist.foreignArtistId,
        }),
      ],
    }),
  })
  const recent = await row(/^Recently played/)
  await recent.findByRole("heading", { name: "Weird Fishes" })
  expect(recent.getByRole("img", { name: "Weird Fishes poster" }).getAttribute("src")).toBe(
    `${cover}?sources=selected%2Clibrary%2CremotePosters%2CtvdbImages`
  )
  const now = await row(/^Now playing/)
  expect(
    now
      .getByRole("article", { name: /^Weird Fishes/ })
      .querySelector("img.watch-art.square")
      ?.getAttribute("src")
  ).toBe(`${cover}?sources=selected%2Clibrary%2CremotePosters%2CtvdbImages`)
  expect(recent.getByRole("link", { name: artist.artistName }).getAttribute("href")).toBe(
    `/artist/${artist.foreignArtistId}`
  )
})

test("a reconnect reads streams, plays and stats again so the rows catch up", async () => {
  const { requests, sources } = serve()
  const recent = await row(/^Recently played/)
  await recent.findByRole("link", { name: "Severance" })
  await (await row(/^Plays/)).findByText("412")
  const open = () =>
    act(() => {
      for (const source of sources) (source as unknown as { onopen: () => void }).onopen()
    })
  open()
  const count = (path: string) => requests.filter(url => url.split("?")[0] === path).length
  const before = ["/api/streams", "/api/plays", "/api/stats/watch"].map(count)
  act(() => {
    for (const source of sources) (source as unknown as { onerror: () => void }).onerror()
  })
  open()
  await waitFor(() =>
    expect(["/api/streams", "/api/plays", "/api/stats/watch"].map(count)).toEqual(before.map(n => n + 1))
  )
})

test("matched titles show their arr poster and keep the lettered card when the image fails", async () => {
  const severance = "https://artworks.thetvdb.com/banners/posters/371980-1.jpg"
  serve({
    streams: () => ({ items: [{ ...stream, posterUrl: severance }, plexStream], servers, count: 2 }),
    plays: () => ({
      items: [{ ...plays[0], posterUrl: severance }, ...plays.slice(1)],
      nextCursor: null,
      total: 3,
      shortPlays: 0,
      days: [],
    }),
  })
  const now = await row(/^Now playing/)
  const stage = (await now.findByRole("article", { name: /^Severance,/ })).querySelector(".home-stage") as HTMLElement
  const images = () => [...stage.querySelectorAll("img")].map(image => image.getAttribute("src"))
  expect(images()).toEqual([severance, severance])
  expect(stage.querySelector("span.watch-art")).toBeNull()
  fireEvent.error(stage.querySelector(".home-stage-poster") as HTMLElement)
  await waitFor(() => expect(images()).toEqual([]))
  expect(stage.querySelector("span.watch-art")).toBeTruthy()
  // A title with no stored poster keeps its lettered art.
  const plex = now.getByRole("article", { name: /^Weird Fishes/ })
  expect(plex.querySelector(".home-stage img")).toBeNull()
  expect(plex.querySelector("span.watch-art")).toBeTruthy()

  const recent = await row(/^Recently played/)
  const poster = await recent.findByRole("img", { name: "Severance poster" })
  expect(poster.getAttribute("src")).toBe(severance)
  expect(recent.getAllByRole("img")).toHaveLength(1)
  fireEvent.error(poster)
  await waitFor(() => expect(recent.queryByRole("img")).toBeNull())
  expect(recent.getAllByText("Severance", { selector: ".poster-title" }).length).toBeGreaterThan(0)
})

test("Recently added switches to Music and keeps unreported episode fields and partial results visible", async () => {
  const episode = { ...stream, artist: null, servers: ["plex", "silo"], addedAt: null, episodeNumber: null }
  const album = {
    ...episode,
    id: "album",
    mediaType: "album",
    title: "In Rainbows",
    artist: "Radiohead",
    artistId: artist.foreignArtistId,
    addedAt: new Date().toISOString(),
  }
  serve({
    added: query =>
      query.get("mediaType") === "album"
        ? { items: [album], unavailable: [] }
        : { items: [episode], unavailable: ["silo"] },
  })
  const added = await row(/^Recently added/)
  const link = await added.findByRole("link", { name: /^Severance,/ })
  expect(link.getAttribute("href")).toBe("/tv/371980")
  expect(added.getByText("S2 · Episode unknown · Chikhai Bardo")).toBeTruthy()
  expect(added.getByText("Added Unknown")).toBeTruthy()
  expect(added.getByRole("alert").textContent).toContain("Silo")
  fireEvent.click(added.getByRole("button", { name: "Music" }))
  expect((await added.findByRole("link", { name: /^In Rainbows,/ })).getAttribute("href")).toBe(
    `/artist/${artist.foreignArtistId}`
  )
  expect(added.getByText("Radiohead")).toBeTruthy()
  expect(added.getByText("Added just now")).toBeTruthy()
  expect(added.queryByRole("alert")).toBeNull()
})

test.each([true, false])("Recently added offers Retry after a failed refetch with cached cards=%s", async populated => {
  const items = populated ? [{ ...stream, servers: ["plex"], artist: null, addedAt: null }] : []
  const fail: (keyof Routes)[] = []
  const { queryClient } = serve({ added: () => ({ items, unavailable: [] }) }, { fail })
  const added = await row(/^Recently added/)
  if (populated) await added.findByRole("link", { name: /^Severance,/ })
  else await added.findByText("No recent additions.")
  fail.push("added")
  await act(() => queryClient.refetchQueries({ queryKey: ["recently-added"] }))
  expect((await added.findByRole("alert")).textContent).toContain("Recently added could not be read.")
  expect(added.queryByText("No recent additions.")).toBeNull()
  if (populated) expect(added.getByRole("link", { name: /^Severance,/ })).toBeTruthy()
  fail.pop()
  fireEvent.click(added.getByRole("button", { name: "Retry" }))
  await waitFor(() => expect(added.queryByRole("alert")).toBeNull())
})

test("Recently added explains when no additions could be read", async () => {
  serve({ added: () => ({ items: [], unavailable: ["plex", "silo"] }) })
  const added = await row(/^Recently added/)
  expect((await added.findByRole("alert")).textContent).toContain("No additions from Plex and Silo could be read.")
  expect(added.queryByText("No recent additions.")).toBeNull()
})

test("a season shares one poster and keeps each episode, time and server in the list", async () => {
  const first = { ...stream, servers: ["plex", "silo"], artist: null, addedAt: null }
  const second = {
    ...first,
    id: "next",
    servers: ["silo", "plex"],
    title: null,
    episodeNumber: 8,
    addedAt: new Date().toISOString(),
  }
  serve({ added: () => ({ items: [second, first, { ...first, id: "previous", seasonNumber: 1 }], unavailable: [] }) })
  const added = await row(/^Recently added/)
  await added.findByText("Season 2 · 2 episodes")
  expect(added.getAllByRole("heading", { level: 3 })).toHaveLength(2)
  fireEvent.click(added.getByRole("button", { name: "Episodes" }))
  const dialog = within(screen.getByRole("dialog", { name: "Severance" }))
  expect(dialog.getByRole("link", { name: "S2 · E8 · Title unknown" }).getAttribute("href")).toBe("/tv/371980")
  expect(dialog.getByText("Added just now · Silo and Plex")).toBeTruthy()
  expect(dialog.getByText("Added Unknown · Plex and Silo")).toBeTruthy()
  expect(dialog.getAllByRole("link")[0].textContent).toBe("S2 · E7 · Chikhai Bardo")
})

test("shelf links are ready before their artwork enters view and images keep the original URL", async () => {
  const posterUrl = "https://artworks.thetvdb.com/banners/posters/371980-1.jpg"
  const observe = vi.fn()
  const disconnect = vi.fn()
  let notify: (entries: { isIntersecting: boolean }[]) => void
  vi.stubGlobal(
    "IntersectionObserver",
    class {
      constructor(callback: typeof notify) {
        notify = callback
      }
      observe = observe
      disconnect = disconnect
    }
  )
  const item = { ...stream, posterUrl, servers: ["plex"], artist: null, addedAt: null }
  serve({
    added: () => ({
      items: [{ ...item, id: "lead", seasonNumber: 1, posterUrl: "https://example.com/lead.jpg" }, item],
      unavailable: [],
    }),
  })
  const added = await row(/^Recently added/)
  const [lead, card] = await added.findAllByRole("link", { name: /^Severance,/ })
  expect(lead.querySelector(".poster-image")?.getAttribute("fetchpriority")).toBe("high")
  expect(card.getAttribute("href")).toBe("/tv/371980")
  expect(observe).toHaveBeenCalledWith(card.querySelector(".catalog-poster"))
  act(() => notify([{ isIntersecting: false }]))
  expect(card.querySelector(".poster-image")).toBeNull()
  act(() => notify([{ isIntersecting: true }]))
  expect(card.querySelector(".poster-image")?.getAttribute("src")).toBe(posterUrl)
  expect(disconnect).toHaveBeenCalled()
})

test("a missing stream image falls back after source permissions decorate the URL", async () => {
  const posterUrl = "/api/music-art/track/unknown?artist=Radiohead"
  serve({ streams: () => ({ items: [{ ...plexStream, posterUrl }], servers, count: 1 }) })
  const now = await row(/^Now playing/)
  const tile = await now.findByRole("article", { name: /^Weird Fishes/ })
  act(() => applySources("library,fanart"))
  const poster = tile.querySelector(".home-stage-poster") as HTMLImageElement
  expect(poster.src).toContain("&sources=library%2Cfanart")
  fireEvent.error(poster)
  expect(tile.querySelector(".home-stage img")).toBeNull()
  expect(tile.querySelector("span.watch-art")).toBeTruthy()
})
