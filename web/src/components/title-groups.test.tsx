import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router"
import { fireEvent, render, screen } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { ArtistPage } from "@/components/artist"
import { DiscoverScreen } from "@/components/discover"
import { RequestsScreen } from "@/components/requests"
import { SearchScreen } from "@/components/search"
import { MoviePage, SeriesPage } from "@/components/title-page"
import { GroupContext, type GroupResponse } from "@/lib/groups"
import { connectionOptions } from "@/lib/connections"
import { requestList } from "@/lib/requests"
import { applySources } from "@/lib/outside-sources"

afterEach(() => vi.unstubAllGlobals())

const kinds = { paused: "radarr", movies: "radarr", series: "sonarr", albums: "lidarr", server: "silo" }
const connections = Object.entries(kinds).map(([id, kind]) => ({
  id,
  kind,
  name: id,
  url: "",
  profileId: "",
  webhookURL: "",
  webhookCredentialsSet: false,
  pathMapping: { from: "", to: "" },
  libraries: [],
  selectedLibraries: [],
}))
const movie = {
  id: 0,
  tmdbId: 42,
  title: "Moon",
  imdbId: "",
  titleSlug: "moon",
  year: 2009,
  overview: "",
  hasFile: false,
}
const watch = { plays: 0, shortPlays: 0, lastPlayedAt: null, viewers: [], units: [] }
const saved = {
  id: "saved",
  ownerId: "owner",
  connectionId: "movies",
  tmdbId: 42,
  movie,
  qualityProfileId: 1,
  rootFolderPath: "/movies",
  state: "accepted",
  problem: "",
  createdAt: "2026-12-20",
  updatedAt: "2026-12-20",
  progressStatus: "imported",
}
const off = { state: "off", options: {}, connections: {} } as const
const disabled = { enabled: false, options: {} }
const requests = { state: "ready", connections: { movies: true }, options: {} } as const

function open(
  path: string,
  groups: Partial<GroupResponse["resolved"]["groups"]>,
  replies: Record<string, unknown> = {},
  options: Partial<GroupResponse["resolved"]> = {},
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  const value: GroupResponse = {
    version: "1",
    setupPending: false,
    kinds,
    settings: { groups: { requests: disabled, playback: disabled, refreshes: disabled }, connections: {}, sources: {} },
    resolved: {
      groups: { requests: off, playback: off, refreshes: off, ...groups },
      recentlyAdded: {},
      sources: {},
      albumConfirmation: false,
      albumDiscovery: false,
      videoDiscovery: false,
      ...options,
    },
  }
  applySources(value.resolved.sources.tmdbApi === "ready" ? "selected,tmdbApi" : "selected")
  const reads: string[] = []
  vi.stubGlobal("fetch", async (path: string) => {
    reads.push(path)
    const api = path.split("?")[0]
    if (api in replies) {
      const reply = await replies[api]
      return reply instanceof Response ? reply : Response.json(reply)
    }
    if (api === "/api/connections") return Response.json(connections)
    return Response.json({}, { status: 404 })
  })
  const root = createRootRoute()
  const getParentRoute = () => root
  const router = createRouter({
    history: createMemoryHistory({ initialEntries: [path] }),
    routeTree: root.addChildren([
      createRoute({ getParentRoute, path: "/movie/$tmdbId", component: MoviePage }),
      createRoute({ getParentRoute, path: "/tv/$tvdbId", component: SeriesPage }),
      createRoute({ getParentRoute, path: "/artist/$foreignArtistId", component: ArtistPage }),
      createRoute({ getParentRoute, path: "/search", component: SearchScreen }),
      createRoute({ getParentRoute, path: "/requests", component: RequestsScreen }),
      createRoute({ getParentRoute, path: "/discover", component: DiscoverScreen }),
    ]),
  })
  render(
    <GroupContext.Provider value={value}>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </GroupContext.Provider>
  )
  return reads
}

test("Playback alone reads title metadata and recorded plays without Arr, refresh or Tautulli prompts", async () => {
  const reads = open(
    "/movie/42?requestId=saved",
    { playback: { state: "ready", connections: { server: true }, options: { recording: "ready" } } },
    {
      "/api/requests/details": { status: "available", title: "Moon", tmdbId: 42, genres: [] },
      "/api/titles/movie/42/watch": watch,
    },
    { sources: { tmdbApi: "ready" } }
  )
  await screen.findByText("No plays yet.")
  expect(screen.getByRole("heading", { name: "Moon" })).toBeTruthy()
  expect(screen.getByRole("link", { name: "Playing" }).getAttribute("href")).toBe("/watching")
  expect(screen.queryByText(/Tautulli|Connect Radarr|Request options/)).toBeNull()
  expect(reads.map(path => path.split("?")[0])).toEqual(["/api/requests/details", "/api/titles/movie/42/watch"])
})

test("Refreshes alone displays stored Sonarr evidence and events without a live request lookup", async () => {
  const reads = open(
    "/tv/7",
    { refreshes: { state: "ready", connections: { series: true, server: true }, options: {} } },
    {
      "/api/requests/title": { title: "Stored series", arrStatus: "imported" },
      "/api/titles/series/7/refresh": {
        rows: [],
        events: [{ id: "1", occurredAt: "2026-12-20", state: "Sent", server: "Silo", detail: "Imported episode" }],
      },
    }
  )
  await screen.findByText("Imported episode")
  expect(screen.getByRole("heading", { name: "Stored series" })).toBeTruthy()
  expect(screen.getByText("Imported")).toBeTruthy()
  expect(screen.queryByRole("button", { name: /Request/ })).toBeNull()
  expect(reads.map(path => path.split("?")[0]).sort()).toEqual([
    "/api/connections",
    "/api/requests/title",
    "/api/titles/series/7/refresh",
  ])
})

test("An artist bookmark skips Lidarr-dependent play resolution when Requests is off", async () => {
  const reads = open("/artist/abc", {
    playback: { state: "ready", connections: { server: true }, options: { recording: "ready" } },
  })
  await screen.findByRole("heading", { name: "Artist · MusicBrainz abc" })
  expect(screen.queryByText(/Lidarr|Monitor artist|Plex|Played/)).toBeNull()
  expect(reads).toEqual([])
})

test("Playback without recording skips watch queries even on a direct movie link", async () => {
  const reads = open("/movie/42", { playback: { state: "ready", connections: { server: true }, options: {} } })
  await screen.findByRole("heading", { name: "Movie · TMDB 42" })
  expect(screen.queryByText(/Watched|Plays did not load|Request/)).toBeNull()
  expect(reads).toEqual([])
})

test("Watched follows import directly when confirmation is off", async () => {
  open(
    "/requests",
    {
      requests,
      playback: { state: "ready", connections: { server: true }, options: { recording: "ready" } },
    },
    {
      "/api/requests": [
        { ...saved, watch: { watched: 1, total: 1, viewers: 1, viewerName: "Alex", endedAt: "2026-12-21" } },
      ],
    }
  )
  await screen.findByRole("img", { name: "Imported, Watched, step 5 of 5" })
  expect(screen.queryByText(/Confirmed/)).toBeNull()
})

test("Requests-only search ignores paused sources and keeps its term on Back from a title", async () => {
  const reads = open(
    "/search?term=Moon&radarr=paused",
    { requests },
    {
      "/api/requests": [],
      "/api/requests/search": [movie],
      "/api/requests/title": {},
      "/api/requests/preview": {
        connectionId: "movies",
        reason: "No matching rule",
        originalLanguage: "",
        managed: false,
        routeToken: "a",
        qualityProfileId: 0,
        rootFolderPath: "",
        detailsProblem: "TMDB details unavailable",
      },
    }
  )
  const link = await screen.findByRole("link", { name: "View movie: Moon" })
  expect(screen.queryByRole("heading", { name: /TV|Artists/ })).toBeNull()
  expect(screen.queryByText(/check libraries/)).toBeNull()
  fireEvent.click(link)
  fireEvent.click(await screen.findByRole("button", { name: "Request" }))
  await screen.findByRole("button", { name: "Request movie" })
  expect(
    screen.queryByText(/Choose tags|Original language|TMDB details unavailable|No matching rule|Watched/)
  ).toBeNull()
  fireEvent.keyDown(document, { key: "Escape" })
  fireEvent.click(screen.getByRole("button", { name: "Back" }))
  await screen.findByRole("link", { name: "View movie: Moon" })
  expect(screen.getByRole("searchbox")).toHaveProperty("value", "Moon")
  expect(reads.filter(path => /paused|watch|refresh|details|tags/.test(path))).toEqual([])
})

test("Requests-only stops at import and ignores a saved Watched filter and disabled rules", async () => {
  const reads = open("/requests?stage=watched&rules=true", { requests }, { "/api/requests": [saved] })
  await screen.findByRole("img", { name: "Imported, step 4 of 4" })
  expect(screen.queryByRole("option", { name: /Music|TV|Watched|Confirmed/ })).toBeNull()
  expect(screen.queryByText(/Request rules|playback history|Confirmation checks/)).toBeNull()
  expect(reads).toEqual(["/api/requests"])
})

test("Album-only discovery leaves out video outages and their prompts", async () => {
  open(
    "/discover",
    { requests: { state: "ready", connections: { albums: true }, options: { discover: "ready" } } },
    {
      "/api/discover": {
        status: "unavailable",
        rows: [
          { name: "Trending TV", kind: "tv", status: "unknown", reason: "TMDB unavailable", cards: [] },
          {
            name: "Upcoming albums",
            kind: "album",
            status: "available",
            cards: [],
            albums: [
              {
                id: 1,
                connectionId: "albums",
                title: "Release",
                releaseDate: "2026-12-21",
                artist: { id: 1, artistName: "Artist", foreignArtistId: "abc", monitored: false },
              },
            ],
          },
        ],
      },
    },
    { albumDiscovery: true }
  )
  await screen.findByRole("button", { name: "Monitor artist" })
  expect(screen.queryByText(/TMDB|TV|movies/)).toBeNull()
})

test.each(["requestId=saved", "connectionId=movies"])(
  "movie bookmark keeps its selected source with %s",
  async search => {
    let release!: () => void
    const pending = new Promise<void>(resolve => {
      release = resolve
    })
    const reads = open(
      `/movie/42?${search}`,
      { requests: { ...requests, connections: { paused: true, movies: true } } },
      {
        "/api/requests": pending.then(() => [{ ...saved, id: "newer", connectionId: "paused" }, saved]),
        "/api/requests/details": { status: "available", title: "Moon", tmdbId: 42, genres: [] },
        "/api/requests/saved": saved,
        "/api/requests/search": [movie],
        "/api/requests/title": { title: "Moon", arrStatus: "imported" },
      },
      { sources: { tmdbApi: "ready" } }
    )
    await screen.findByText("Checking requests…")
    release()
    await screen.findByRole("button", { name: /View request progress/ })
    await screen.findByRole("heading", { name: "Moon" })
    expect(reads).toContain("/api/requests/saved")
    const urls = reads.map(path => new URL(path, "http://localhost"))
    expect(urls.filter(url => url.pathname === "/api/requests").map(url => url.searchParams.get("identity"))).toEqual([
      "tmdb:42",
    ])
    expect(
      urls.filter(url => url.pathname === "/api/requests/search").map(url => url.searchParams.get("connectionId"))
    ).toEqual(["movies"])
  }
)

test.each(["requestId=release", "connectionId=albums"])(
  "artist bookmark reads only the artist and its releases with %s",
  async search => {
    const mbid = "5b11f4ce-a62d-471e-81fc-a69a8278c7da"
    const record = {
      ...saved,
      movie: undefined,
      tmdbId: undefined,
      connectionId: "albums",
      kind: "release",
      artistMbid: mbid.toUpperCase(),
      id: "release",
      releaseGroupId: "group",
    }
    const reads = open(
      `/artist/${mbid}?${search}`,
      { requests: { ...requests, connections: { albums: true } } },
      {
        "/api/requests": [record],
        "/api/requests/search": { artists: [] },
        "/api/requests/release": record,
      }
    )
    await screen.findByText(/albums lookup has no match/)
    expect(reads.filter(path => path.split("?")[0] === "/api/requests")).toEqual([
      `/api/requests?identity=artist%3A${mbid}`,
    ])
  }
)

test.each([
  ["/movie/42", "tmdb:42", "Movie · TMDB 42"],
  ["/tv/7", "tvdb:7", "TV · TVDB 7"],
  ["/artist/abc", "artist:abc", "Artist · MusicBrainz abc"],
])("paused %s has no cached request error or retry", async (path, identity, name) => {
  const client = new QueryClient()
  for (const queryKey of [requestList(identity).queryKey, connectionOptions.queryKey]) {
    await client.prefetchQuery({ queryKey, queryFn: () => Promise.reject(new Error("Unavailable")), retry: false })
    expect(client.getQueryState(queryKey)?.status).toBe("error")
  }
  const reads = open(path, { playback: { state: "ready", connections: { server: true }, options: {} } }, {}, {}, client)
  await screen.findByRole("heading", { name })
  expect(screen.queryByRole("alert")).toBeNull()
  expect(screen.queryByRole("button", { name: "Try again" })).toBeNull()
  expect(reads).toEqual([])
})

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>(done => {
    resolve = done
  })
  return { promise, resolve }
}

const savedSeries = {
  ...saved,
  connectionId: "series",
  movie: undefined,
  tmdbId: undefined,
  tvdbId: 7,
  series: null,
  seasons: [1],
  allSeasons: false,
  progress: { total: 1, current: 1, downloading: 0 },
}
const savedArtist = {
  ...saved,
  connectionId: "albums",
  movie: undefined,
  tmdbId: undefined,
  kind: "artist",
  artistMbid: "abc",
  title: "Moon",
}

test.each([
  { page: "saved movie", path: "/movie/42", record: saved },
  { page: "unsaved movie", path: "/movie/42", record: undefined },
  { page: "saved series", path: "/tv/7", record: savedSeries },
  { page: "late artist request", path: "/artist/abc", record: savedArtist },
])("$page keeps title details and retries Connections only on demand after three retries", async ({ path, record }) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryDefaults(connectionOptions.queryKey, { retry: 3, retryDelay: 0 })
  const list = deferred<unknown[]>()
  const retry = deferred<Response>()
  let recovering = false
  const reads = open(
    path,
    { requests: { ...requests, connections: { movies: true, series: true, albums: true } } },
    {
      get "/api/connections"() {
        return recovering ? retry.promise : Response.json({}, { status: 503 })
      },
      "/api/requests": record === savedArtist ? list.promise : record ? [record] : [],
      "/api/requests/saved": record,
      "/api/requests/details": { status: "available", title: "Moon", tmdbId: 42, genres: [] },
      "/api/requests/search": record === savedArtist ? { artists: [] } : [],
      "/api/requests/title": {},
    },
    { sources: { tmdbApi: "ready" } },
    client
  )
  const button = { name: "Try again" }
  await screen.findByRole("button", button)
  if (record) {
    list.resolve([record])
    await screen.findByText("Connection unavailable")
  }
  const attempts = () => reads.filter(path => path === "/api/connections").length
  expect(attempts()).toBe(4)
  recovering = true
  fireEvent.click(screen.getByRole("button", button))
  await screen.findByText("Loading...")
  expect(screen.getByRole("heading", { name: "Moon" })).toBeTruthy()
  if (record) expect(screen.getByText("Loading connection details...")).toBeTruthy()
  retry.resolve(Response.json(connections))
  if (record) await screen.findByText(record.connectionId)
  else await screen.findByRole("button", { name: "Request" })
  expect(screen.queryByRole("button", button)).toBeNull()
  expect(attempts()).toBe(5)
})

test.each([
  { page: "saved", records: [{ ...saved, title: "Moon" }], name: "Moon" },
  { page: "failed", records: [{ ...saved, movie: null, state: "failed", title: "" }], name: "Movie · TMDB 42" },
  { page: "unsaved", records: [], name: "Movie · TMDB 42" },
])("$page movie keeps its evidence during a Connections retry without TMDB", async ({ records, name }) => {
  const retry = deferred<Response>()
  let recovering = false
  open(
    "/movie/42",
    {
      requests,
      playback: { state: "ready", connections: { server: true }, options: { recording: "ready" } },
    },
    {
      get "/api/connections"() {
        return recovering ? retry.promise : Response.json({}, { status: 503 })
      },
      "/api/requests": records,
      "/api/requests/saved": records[0],
      "/api/requests/search": [],
      "/api/requests/title": {},
      "/api/titles/movie/42/watch": watch,
    }
  )
  await screen.findByText("No plays yet.")
  recovering = true
  fireEvent.click(await screen.findByRole("button", { name: "Try again" }))
  await screen.findByText("Loading...")
  expect(screen.getByRole("heading", { name })).toBeTruthy()
  expect(screen.getByText("No plays yet.")).toBeTruthy()
  if (records.length) expect(screen.getByText("Request details")).toBeTruthy()
  retry.resolve(Response.json(connections))
  await screen.findByRole("button", { name: records.length ? "Request options" : "Request" })
})

test("A recovered Connections read waits for Radarr before offering the movie request action", async () => {
  const lookup = deferred<unknown[]>()
  let recovering = false
  open(
    "/movie/42",
    { requests },
    {
      get "/api/connections"() {
        return recovering ? connections : Response.json({}, { status: 503 })
      },
      "/api/requests": [],
      "/api/requests/details": { status: "available", title: "Moon", tmdbId: 42, genres: [] },
      "/api/requests/search": lookup.promise,
      "/api/requests/title": { title: "Moon", arrStatus: "imported" },
    },
    { sources: { tmdbApi: "ready" } }
  )
  const retry = await screen.findByRole("button", { name: "Try again" })
  recovering = true
  fireEvent.click(retry)
  await screen.findByText("Imported")
  expect(screen.queryByRole("button", { name: "Request" })).toBeNull()
  lookup.resolve([{ ...movie, id: 9 }])
  await screen.findByRole("button", { name: "Request options" })
})

test("Refreshes alone keeps the event log visible while library status loads after a Connections retry", async () => {
  const status = deferred<unknown>()
  let recovering = false
  open(
    "/movie/42",
    { refreshes: { state: "ready", connections: { movies: true, server: true }, options: {} } },
    {
      get "/api/connections"() {
        return recovering ? connections : Response.json({}, { status: 503 })
      },
      "/api/requests/title": status.promise,
      "/api/titles/movie/42/refresh": {
        rows: [],
        events: [{ id: "1", occurredAt: "2026-12-20", state: "Sent", server: "Silo", detail: "Imported file" }],
      },
    }
  )
  await screen.findByText("Imported file")
  recovering = true
  fireEvent.click(await screen.findByRole("button", { name: "Try again" }))
  await screen.findByText("Checking library status…")
  expect(screen.getByText("Imported file")).toBeTruthy()
  status.resolve({ title: "Moon", arrStatus: "imported" })
  await screen.findByRole("heading", { name: "Moon" })
})
