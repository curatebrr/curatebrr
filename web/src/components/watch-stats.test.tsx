import { ownerGroups } from "@/test/groups"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router"
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { createAppRouter } from "@/router"

afterEach(() => vi.unstubAllGlobals())

const count = (plays: number, watchedSeconds: number, unknownWatched = 0) => ({
  plays,
  watchedSeconds: plays > 0 && unknownWatched === plays ? null : watchedSeconds,
  unknownWatched,
})
const zero = count(0, 0)
const days = (n: number) =>
  Array.from({ length: n }, (_, i) => {
    const date = new Date()
    date.setDate(date.getDate() - (n - 1 - i))
    const day = `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")}`
    const plays = i === n - 2 ? 4 : 1
    return { start: day, values: [plays], plays, unknownWatched: 0 }
  })
const stats = {
  period: "7d",
  from: "2026-12-05T06:00:00Z",
  groupBy: "day",
  show: "plays",
  splitBy: "none",
  groupOptions: [{ value: "day" }, { value: "week", off: "period" }, { value: "month", off: "period" }],
  splitOptions: [{ value: "none" }, { value: "type" }, { value: "server", off: "one-server" }, { value: "viewer" }],
  plays: 10,
  watchedSeconds: 36_000,
  unknownWatched: 1,
  viewers: 2,
  peak: { streams: 3, directPlay: 2, transcode: 1, at: "2026-12-10T03:20:00Z" },
  lastPlayAt: null,
  chart: { series: [{ key: "all", name: null, total: 10 }], buckets: days(7) },
  hours: Array.from({ length: 24 }, (_, hour) =>
    hour === 21 ? count(6, 20_000) : hour === 8 ? count(4, 16_000) : zero
  ),
  weekdays: Array.from({ length: 7 }, (_, day) => (day === 5 ? count(7, 30_000) : day === 0 ? count(3, 6_000) : zero)),
  platforms: [
    { value: "tvOS", plays: 6 },
    { value: null, plays: 4 },
  ],
  playMethods: [
    { value: "direct_play", plays: 6 },
    { value: "transcode", plays: 3 },
    { value: null, plays: 1 },
  ],
  leaderboards: { played: {}, popular: {}, libraries: [] },
  topTitles: [
    { mediaType: "movie", tmdbId: 438631, tvdbId: null, name: "Dune", artistId: null, people: 1, ...count(4, 20_000) },
    { mediaType: "episode", tvdbId: null, tmdbId: null, name: "Bluey", artistId: null, people: 1, ...count(3, 3_000) },
    { mediaType: null, tmdbId: null, tvdbId: null, name: null, artistId: null, people: 1, ...count(1, 0, 1) },
  ],
  topViewers: [
    { key: "viewer:1", name: "Mara", serverKind: "silo", ...count(6, 30_000) },
    { key: "viewer:2", name: "Soren", serverKind: "plex", ...count(4, 6_000, 1) },
  ],
}

// A list route answers its items, or what a function returns, such as a failed or late response.
type ListRoute = unknown[] | (() => Promise<Response>)
const listed = (route: ListRoute) => (typeof route === "function" ? route() : { items: route })
const failed = async () => new Response("{}", { status: 500 })

function serve(
  path: string,
  respond: (query: URLSearchParams) => unknown,
  connections: unknown[] = [],
  viewers: ListRoute = [
    { id: 1, name: "Mara", serverKind: "silo", personId: null },
    { id: 2, name: "Soren", serverKind: "plex", personId: null },
  ],
  people: ListRoute = []
) {
  const requests: URLSearchParams[] = []
  vi.stubGlobal(
    "EventSource",
    class extends EventTarget {
      close() {}
    }
  )
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const [route, search] = String(input).split("?")
      const query = new URLSearchParams(search)
      if (route === "/api/stats/watch") requests.push(query)
      const data =
        route === "/auth/status"
          ? { setupRequired: false, authenticated: true, groups: ownerGroups() }
          : route === "/api/auth/me"
            ? { username: "owner" }
            : route === "/api/servers"
              ? { items: [] }
              : route === "/api/mismatches"
                ? { items: [], lastCompare: null, unanswered: [] }
                : route === "/api/connections"
                  ? connections
                  : route === "/api/streams"
                    ? { items: [], servers: [], count: 0 }
                    : route === "/api/viewers"
                      ? await listed(viewers)
                      : route === "/api/people"
                        ? await listed(people)
                        : route === "/api/watch/tautulli/tautulli-1"
                          ? { status: "error", rowsRead: 1200, total: 5000, cutoff: "" }
                          : route === "/api/stats/watch"
                            ? respond(query)
                            : undefined
      if (data === undefined) throw new Error(`Unexpected request ${input}`)
      if (data instanceof Response) return data
      return new Response(JSON.stringify(data), {
        headers: { "Content-Type": "application/json", "Curatebrr-Sources": "selected,library" },
      })
    })
  )
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const router = createAppRouter(createMemoryHistory({ initialEntries: [path] }), queryClient)
  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return { requests, router, queryClient }
}

test("Play stats sits after Watching and shows Unknown as its own bucket", async () => {
  serve("/stats?period=7d", () => stats)
  await screen.findByRole("heading", { name: "Play stats", level: 1 })
  const nav = screen.getAllByRole("navigation")[0]
  const names = within(nav)
    .getAllByRole("link")
    .map(link => link.textContent)
  expect(names.indexOf("Play stats")).toBe(names.findIndex(name => name?.startsWith("Playing")) + 1)

  await screen.findByText("Most streams at once")
  expect(screen.getByText("1 play without a duration")).toBeTruthy()
  const platforms = screen.getByRole("region", { name: "By platform" })
  expect(within(platforms).getByText("Unknown")).toBeTruthy()
  const methods = screen.getByRole("region", { name: "By play method" })
  expect(within(methods).getByText("Unknown")).toBeTruthy()
  expect(
    screen.getByRole("img", { name: /Plays by the hour they started\. Busiest hour 21:00 with 6 plays/ })
  ).toBeTruthy()

  const byHour = screen.getByRole("list", { name: /^Plays by the hour they started/ })
  expect(within(byHour).getAllByRole("listitem")).toHaveLength(24)
  expect(within(byHour).getByText("21:00: 6 plays")).toBeTruthy()

  const titles = screen.getByRole("region", { name: "Top titles" })
  expect(within(titles).getByRole("link", { name: "Dune" }).getAttribute("href")).toBe("/movie/438631")
  expect(within(titles).queryByRole("link", { name: "Bluey" })).toBeNull()
  expect(within(titles).getByText("Bluey")).toBeTruthy()
  expect(within(titles).getByText("Media type unknown")).toBeTruthy()
  const viewers = screen.getByRole("region", { name: "Top users" })
  expect(within(viewers).getAllByRole("row")[1].textContent).toContain("Mara")
})

test("an option that is off is disabled with its reason", async () => {
  serve("/stats?period=7d&type=episode", () => ({
    ...stats,
    splitOptions: [
      { value: "none" },
      { value: "type", off: "filtered" },
      { value: "server", off: "one-server" },
      { value: "viewer" },
    ],
  }))
  const group = await screen.findByRole("group", { name: "Group by" })
  expect(within(group).getByRole("button", { name: "Month" }).hasAttribute("disabled")).toBe(true)
  expect(within(group).getByRole("button", { name: "Day" }).hasAttribute("disabled")).toBe(false)
  const reasons = Array.from(screen.getByText(/Month needs 90 days/).closest("ul")?.children ?? []).map(
    item => item.textContent
  )
  expect(reasons).toEqual([
    "Week is off. Week needs 30 days to 1 year.",
    "Month is off. Month needs 90 days or more.",
    "Media type split is off. Media type is set to TV.",
    "Media server split is off. Only one media server is connected.",
  ])
  const split = screen.getByRole("combobox", { name: "Split by" })
  fireEvent.click(split)
  const menu = screen.getByRole("listbox", { name: "Split by" })
  const option = within(menu).getByRole("option", {
    name: "Media type",
    description: "Media type is set to TV. Choose All media to split by type.",
  })
  expect(option.getAttribute("aria-disabled")).toBe("true")
  const server = within(menu).getByRole("option", { name: "Media server" })
  expect(server.getAttribute("aria-disabled")).toBe("true")
  expect(server.textContent).toBe("Media serverOnly one media server is connected.")
  expect(within(menu).getByRole("option", { name: "None", selected: true })).toBeTruthy()
  fireEvent.click(option)
  expect(screen.getByRole("listbox", { name: "Split by" })).toBeTruthy()
  expect(split.textContent).toBe("None")
})

test("Split by opens from the keyboard, steps past an off option and closes like a select", async () => {
  const { router } = serve("/stats?period=7d", query => ({ ...stats, splitBy: query.get("split") ?? "none" }))
  const split = await screen.findByRole("combobox", { name: "Split by" })
  const active = () => document.getElementById(split.getAttribute("aria-activedescendant") ?? "")?.textContent
  split.focus()

  for (const key of ["Enter", " ", "ArrowDown"]) {
    fireEvent.keyDown(split, { key })
    expect(split.getAttribute("aria-expanded")).toBe("true")
    expect(active()).toBe("None")
    fireEvent.keyDown(split, { key: "Escape" })
    expect(split.getAttribute("aria-expanded")).toBe("false")
    expect(screen.queryByRole("listbox")).toBeNull()
    expect(document.activeElement).toBe(split)
  }

  fireEvent.keyDown(split, { key: "ArrowDown" })
  fireEvent.keyDown(split, { key: "ArrowDown" })
  expect(active()).toBe("Media type")
  fireEvent.keyDown(split, { key: "ArrowDown" })
  expect(active()).toMatch(/^User/)
  fireEvent.keyDown(split, { key: "ArrowDown" })
  expect(active()).toMatch(/^User/)
  fireEvent.keyDown(split, { key: "Tab" })
  expect(screen.queryByRole("listbox")).toBeNull()
  expect(router.state.location.search).toEqual({ period: "7d" })

  fireEvent.click(split)
  fireEvent.pointerDown(document.body)
  expect(screen.queryByRole("listbox")).toBeNull()

  fireEvent.keyDown(split, { key: "ArrowDown" })
  fireEvent.keyDown(split, { key: "End" })
  fireEvent.keyDown(split, { key: "Enter" })
  expect(screen.queryByRole("listbox")).toBeNull()
  await waitFor(() => expect(router.state.location.search).toEqual({ period: "7d", split: "viewer" }))
  await waitFor(() => expect(split.textContent).toBe("User"))
})

test("Enter does not pick a split that a refresh turned off while the menu was open", async () => {
  let typeOff = false
  const { router, queryClient } = serve("/stats?period=7d", () => ({
    ...stats,
    splitOptions: stats.splitOptions.map(option =>
      option.value === "type" && typeOff ? { ...option, off: "one-server" } : option
    ),
  }))
  const split = await screen.findByRole("combobox", { name: "Split by" })
  split.focus()
  fireEvent.keyDown(split, { key: "ArrowDown" })
  fireEvent.keyDown(split, { key: "ArrowDown" })
  expect(document.getElementById(split.getAttribute("aria-activedescendant") ?? "")?.textContent).toBe("Media type")

  typeOff = true
  await queryClient.invalidateQueries()
  await waitFor(() =>
    expect(screen.getByRole("option", { name: /^Media type/ }).getAttribute("aria-disabled")).toBe("true")
  )
  fireEvent.keyDown(split, { key: "Enter" })
  expect(router.state.location.search).toEqual({ period: "7d" })
})

test("period, group, show and split go into the address and the request", async () => {
  const { requests, router } = serve("/stats", query => ({
    ...stats,
    period: query.get("period") ?? "30d",
    show: query.get("show") ?? "plays",
    splitBy: query.get("split") ?? "none",
    groupOptions: [{ value: "day" }, { value: "week" }, { value: "month", off: "period" }],
  }))
  await screen.findByText("Most streams at once")
  expect(requests[0].get("period")).toBeNull()
  expect(requests[0].get("tz")).toBeTruthy()

  fireEvent.click(within(screen.getByRole("group", { name: "Period" })).getByRole("button", { name: "90 days" }))
  await waitFor(() => expect(router.state.location.search).toMatchObject({ period: "90d" }))
  fireEvent.click(within(screen.getByRole("group", { name: "Group by" })).getByRole("button", { name: "Week" }))
  fireEvent.click(within(screen.getByRole("group", { name: "Show" })).getByRole("button", { name: "Duration" }))
  fireEvent.click(screen.getByRole("combobox", { name: "Split by" }))
  fireEvent.click(screen.getByRole("option", { name: "User" }))
  await waitFor(() =>
    expect(router.state.location.search).toEqual({ period: "90d", group: "week", show: "hours", split: "viewer" })
  )
  await waitFor(() => expect(requests.at(-1)?.toString()).toContain("split=viewer"))
  const last = requests.at(-1)
  expect([last?.get("period"), last?.get("group"), last?.get("show"), last?.get("split")]).toEqual([
    "90d",
    "week",
    "hours",
    "viewer",
  ])
})

test("an empty range offers the shortest period that has a play, under a paused import", async () => {
  const last = new Date()
  last.setDate(last.getDate() - 20)
  const { requests, router } = serve(
    "/stats?period=7d",
    query =>
      query.get("period") !== "7d"
        ? stats
        : {
            ...stats,
            plays: 0,
            watchedSeconds: null,
            unknownWatched: 0,
            viewers: 0,
            peak: null,
            lastPlayAt: last.toISOString(),
          },
    [
      {
        id: "tautulli-1",
        kind: "tautulli",
        name: "Tautulli",
        url: "http://tautulli",
        profileId: "",
        webhookURL: "",
        webhookCredentialsSet: false,
        pathMapping: { from: "", to: "" },
        libraries: null,
        selectedLibraries: null,
      },
    ]
  )
  await screen.findByRole("heading", { name: "No plays in the last 7 days" })
  expect(await screen.findByText(/Import paused\. 1,200 of 5,000 rows are in\./)).toBeTruthy()
  await waitFor(() => expect(requests.filter(query => query.get("period") === "7d")).toHaveLength(2))
  expect(screen.getByText(/Try 30 days\./)).toBeTruthy()
  fireEvent.click(screen.getByRole("button", { name: "Show 30 days" }))
  await waitFor(() => expect(router.state.location.search).toEqual({}))
  await screen.findByText("Most streams at once")
})

test.each([
  { split: "server", key: "silo", total: null, label: "Unknown" },
  { split: "viewer", key: "viewer:1", total: null, label: "Unknown" },
  { split: "type", key: "track", total: 0, label: "0 h" },
])("a $split split with $label duration names no leader", async ({ split, key, total, label }) => {
  const unknownWatched = total === null ? 1 : 0
  serve(`/stats?group=week&show=hours&split=${split}`, () => ({
    ...stats,
    period: "30d",
    groupBy: "week",
    show: "hours",
    splitBy: split,
    plays: 1,
    watchedSeconds: total,
    unknownWatched,
    chart: {
      series: [{ key, name: null, total }],
      buckets: [
        { start: "2026-11-30", values: [0], plays: 0, unknownWatched: 0 },
        { start: "2026-12-07", values: [total], plays: 1, unknownWatched },
      ],
    },
  }))
  const legend = await screen.findByRole("list", { name: "Series" })
  expect(legend.textContent).toContain(label)
  expect(screen.queryByText(/leads|played the most/)).toBeNull()
})

test("hours no play reported read Unknown, never 0 h", async () => {
  const [first, second] = days(2)
  serve("/stats?period=7d&show=hours&split=type", () => ({
    ...stats,
    show: "hours",
    splitBy: "type",
    chart: {
      series: [
        { key: "movie", name: null, total: 7200 },
        { key: "other", name: null, total: null },
      ],
      buckets: [
        { start: first.start, values: [null, null], plays: 2, unknownWatched: 2 },
        { start: second.start, values: [7200, null], plays: 2, unknownWatched: 1 },
      ],
    },
    weekdays: Array.from({ length: 7 }, (_, day) => (day === 6 ? count(7, 0, 7) : day === 0 ? count(3, 7200) : zero)),
  }))
  const legend = await screen.findByRole("list", { name: "Series" })
  expect(legend.textContent).toContain("Other Unknown")
  expect(legend.textContent).toContain("Movies 2 h")
  expect(screen.getByText(/Movies leads every day/)).toBeTruthy()
  const chart = screen.getByRole("list", { name: /^Play duration per day/ })
  const [unknownDay, knownDay] = within(chart).getAllByRole("listitem")
  expect(unknownDay.textContent).toMatch(/: Unknown\nMovies Unknown\nOther Unknown$/)
  expect(knownDay.textContent).toMatch(/: 2 h\nMovies 2 h\nOther Unknown$/)
  expect(screen.getByText(/1 play has no play duration|3 plays have no play duration/)).toBeTruthy()
  const weekdays = screen.getByRole("list", { name: /^Play duration by the weekday/ })
  expect(within(weekdays).getByText("Sunday: Unknown")).toBeTruthy()
  expect(within(weekdays).getByText("Tuesday: 0 h")).toBeTruthy()
})

test("hours columns keep one decimal, play methods add to 100 and viewers read one way", async () => {
  serve(
    "/stats?period=7d&split=viewer",
    () => ({
      ...stats,
      splitBy: "viewer",
      chart: {
        series: [
          { key: "viewer:1", name: "Mara", total: 6 },
          { key: "viewer:3", name: "Mara", total: 4 },
        ],
        buckets: days(7).map(bucket => ({ ...bucket, values: [bucket.values[0], 0] })),
      },
      playMethods: [
        { value: "direct_play", plays: 1 },
        { value: "direct_stream", plays: 1 },
        { value: "transcode", plays: 1 },
      ],
      topTitles: [
        { mediaType: "movie", tmdbId: 1, tvdbId: null, name: "Heat", artistId: null, people: 1, ...count(2, 37_080) },
        {
          mediaType: "movie",
          tmdbId: 2,
          tvdbId: null,
          name: "Arrival",
          artistId: null,
          people: 1,
          ...count(1, 10_800),
        },
      ],
      topViewers: [
        { key: "viewer:1", name: "Mara", serverKind: "silo", ...count(6, 30_000) },
        { key: "viewer:3", name: "Mara", serverKind: "plex", ...count(4, 6_000) },
      ],
    }),
    [],
    [
      { id: 1, name: "Mara", serverKind: "silo", personId: null },
      { id: 3, name: "Mara", serverKind: "plex", personId: null },
    ]
  )
  const titles = await screen.findByRole("region", { name: "Top titles" })
  const durationColumn = within(titles)
    .getAllByRole("row")
    .slice(1)
    .map(row => row.lastElementChild?.textContent)
  expect(durationColumn).toEqual(["10.3 h", "3.0 h"])
  const methods = screen.getByRole("region", { name: "By play method" })
  const shares = within(methods)
    .getAllByText(/^\d+%$/)
    .map(share => Number(share.textContent?.replace("%", "")))
  expect(shares).toEqual([34, 33, 33])
  const viewers = screen.getByRole("region", { name: "Top users" })
  const names = within(viewers)
    .getAllByRole("row")
    .slice(1)
    .map(row => row.firstElementChild?.textContent)
  expect(names).toEqual(["MMara (Silo)", "MMara (Plex)"])
  expect(screen.getByRole("list", { name: "Series" }).textContent).toContain("Mara (Silo)")
})

test("a person the owner joined is one choice, one top viewer and one series", async () => {
  const soren = [
    { id: 2, name: "Soren", serverKind: "plex", personId: 9 },
    { id: 4, name: "soren", serverKind: "silo", personId: 9 },
  ]
  const { requests, router } = serve(
    "/stats?period=7d&split=viewer",
    query =>
      query.get("person")
        ? {
            ...stats,
            splitBy: "none",
            splitOptions: stats.splitOptions.map(option =>
              option.value === "viewer" ? { ...option, off: "filtered" } : option
            ),
            topViewers: [{ key: "person:9", name: "Soren", serverKind: null, ...count(4, 6_000) }],
          }
        : {
            ...stats,
            viewers: 2,
            splitBy: "viewer",
            chart: {
              series: [
                { key: "person:9", name: "Soren", total: 6 },
                { key: "viewer:1", name: "Mara", total: 4 },
              ],
              buckets: days(7).map(bucket => ({ ...bucket, values: [bucket.values[0], 0] })),
            },
            topViewers: [
              { key: "person:9", name: "Soren", serverKind: null, ...count(6, 30_000) },
              { key: "viewer:1", name: "Mara", serverKind: "silo", ...count(4, 6_000) },
            ],
          },
    [],
    [{ id: 1, name: "Mara", serverKind: "silo", personId: null }, ...soren],
    [{ id: 9, name: "Soren", viewers: soren }]
  )
  const filter = await screen.findByRole("combobox", { name: "User or person" })
  await waitFor(() =>
    expect(
      within(filter)
        .getAllByRole("option")
        .map(option => option.textContent)
    ).toEqual(["All users", "Mara", "Soren"])
  )
  const viewers = await screen.findByRole("region", { name: "Top users" })
  expect(
    within(viewers)
      .getAllByRole("row")
      .slice(1)
      .map(row => row.firstElementChild?.textContent)
  ).toEqual(["SSoren", "MMara"])
  expect(screen.getByRole("list", { name: "Series" }).textContent).toContain("Soren")

  fireEvent.change(filter, { target: { value: "person:9" } })
  await waitFor(() => expect(router.state.location.search).toMatchObject({ person: 9 }))
  expect(router.state.location.search).not.toHaveProperty("viewer")
  await waitFor(() => expect(requests.at(-1)?.get("person")).toBe("9"))
  expect(requests.at(-1)?.get("viewer")).toBeNull()
  expect((await screen.findByText(/Person is set to Soren\./)).textContent).toBe(
    "User split is off. Person is set to Soren."
  )
})

test("a failed people read keeps joined viewers choosable and offers a retry", async () => {
  const soren = [
    { id: 2, name: "Soren", serverKind: "plex", personId: 9 },
    { id: 4, name: "soren", serverKind: "silo", personId: 9 },
  ]
  let peopleRead = 0
  serve(
    "/stats?period=7d",
    () => stats,
    [],
    [{ id: 1, name: "Mara", serverKind: "silo", personId: null }, ...soren],
    async () =>
      ++peopleRead === 1
        ? failed()
        : new Response(JSON.stringify({ items: [{ id: 9, name: "Soren", viewers: soren }] }))
  )
  const filter = await screen.findByRole("combobox", { name: "User or person" })
  const options = () =>
    within(filter)
      .getAllByRole("option")
      .map(option => option.textContent)
  const notice = await screen.findByRole("alert")
  expect(notice.textContent).toBe("People could not be read, so joined users are listed one by one. Retry")
  await waitFor(() => expect(options()).toEqual(["All users", "Mara", "soren (Silo)", "Soren (Plex)"]))
  expect(filter.matches(":enabled")).toBe(true)
  fireEvent.click(within(notice).getByRole("button", { name: "Retry" }))
  await waitFor(() => expect(options()).toEqual(["All users", "Mara", "Soren"]))
  expect(screen.queryByRole("alert")).toBeNull()
})

test("duration boards keep popularity in people, link known artists and preserve unknowns", async () => {
  const artist = {
    mediaType: "track",
    name: "Radiohead",
    tmdbId: null,
    tvdbId: null,
    artistId: "radiohead-id",
    people: 2,
    ...count(3, 0, 3),
  }
  serve("/stats?show=hours&type=track", () => ({
    ...stats,
    show: "hours",
    peak: { ...stats.peak, directPlay: null, transcode: null },
    leaderboards: {
      played: { track: [artist] },
      popular: { track: [artist] },
      libraries: [{ serverKind: "plex", serverId: "one", libraryId: null, name: null, ...count(3, 0, 3) }],
    },
  }))
  const boards = within(await screen.findByRole("region", { name: "Leaderboards" }))
  expect(boards.getAllByRole("heading", { level: 3 })).toHaveLength(2)
  fireEvent.click(boards.getByRole("button", { name: "Most popular" }))
  expect(boards.getByRole("region", { name: "Most popular artists" })).toBeTruthy()
  fireEvent.click(boards.getByRole("button", { name: "Compare" }))
  expect(boards.getAllByRole("heading", { level: 3 })).toHaveLength(3)
  for (const link of boards.getAllByRole("link", { name: "Radiohead" }))
    expect(link.getAttribute("href")).toBe("/artist/radiohead-id")
  const popular = within(boards.getByRole("region", { name: "Most popular artists" }))
  expect(popular.getByRole("list", { name: "People" }).textContent).toContain("Radiohead2")
  expect(popular.getByRole("presentation").getAttribute("src")).toBe(
    "/api/music-art/artist/radiohead-id?name=Radiohead&sources=selected%2Clibrary"
  )
  expect(boards.getAllByText("Unknown")).toHaveLength(2)
  expect(boards.getByText("Unknown library")).toBeTruthy()
  expect(screen.getByText("Unknown direct play · Unknown transcode")).toBeTruthy()
})

test("A track credit without an artist ID searches music history with the current scope", async () => {
  const credit = {
    mediaType: "track",
    tmdbId: null,
    tvdbId: null,
    name: "Echo & Air",
    artistId: null,
    people: 1,
    ...count(3, 600),
  }
  serve("/stats?period=7d&viewer=1", () => ({ ...stats, topTitles: [credit] }))
  const link = await screen.findByRole("link", { name: "Search music history for Echo & Air" })
  const url = new URL(link.getAttribute("href") ?? "", window.location.origin)
  expect(url.pathname).toBe("/watching")
  expect(link.closest("tr")?.querySelector("img")?.getAttribute("src")).toBe(
    "/api/music-art/artist/unknown?name=Echo+%26+Air&sources=selected%2Clibrary"
  )
  expect(Object.fromEntries(url.searchParams)).toEqual({ q: "Echo & Air", type: "track", range: "7d", viewer: "1" })
  expect(url.hash).toBe("#history-heading")
})
