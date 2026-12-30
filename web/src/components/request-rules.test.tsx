import { ownerGroups } from "@/test/groups"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router"
import { createAppRouter } from "@/router"
import type { RequestRule, SavedRule } from "@/lib/request-rules"

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const movie: SavedRule = {
  name: "All movies",
  kind: "movie",
  originalLanguage: "",
  connectionId: "r",
  qualityProfileId: 0,
  rootFolderPath: "",
  arrGeneration: 0,
}
const series: SavedRule = {
  ...movie,
  name: "Korean TV",
  kind: "tv",
  originalLanguage: "ko",
  anime: false,
  connectionId: "s",
  arrGeneration: 4,
}
const connections = [
  { id: "r", name: "Cinema", kind: "radarr" },
  { id: "s", name: "TV", kind: "sonarr" },
].map(item => ({
  ...item,
  url: "",
  profileId: "",
  webhookURL: "",
  webhookCredentialsSet: false,
  pathMapping: { from: "", to: "" },
  libraries: [],
  selectedLibraries: [],
}))
const options = {
  qualityProfiles: [
    { id: 7, name: "HD" },
    { id: 9, name: "Ultra HD" },
  ],
  rootFolders: [
    { id: 1, path: "/library" },
    { id: 2, path: "/anime" },
  ],
  defaults: {
    qualityProfileId: 7,
    rootFolderPath: "/library",
    anime: { qualityProfileId: 9, rootFolderPath: "/anime" },
  },
}

function button(name: string) {
  return screen.getByRole("button", { name })
}
function row(number: number) {
  return within(screen.getByRole("region", { name: `Rule ${number}` }))
}
function change(element: HTMLElement, value: string) {
  fireEvent.change(element, { target: { value } })
}
async function openRules(initial: SavedRule[], choices = options) {
  const server = {
    rules: initial,
    writes: [] as RequestRule[][],
    paths: [] as string[],
    conflict: false,
    revision: "first",
    catalog: { arrGeneration: 0, tags: [{ id: 1, label: "cinema" }] },
  }
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    server.paths.push(url)
    if (url === "/auth/status")
      return Response.json({
        setupRequired: false,
        authenticated: true,
        groups: ownerGroups({ r: "radarr", s: "sonarr" }),
      })
    if (url === "/api/auth/me") return Response.json({ username: "owner" })
    if (url === "/api/servers" || url === "/api/mismatches")
      return Response.json({ items: [], lastCompare: null, unanswered: [] })
    if (url === "/api/streams") return Response.json({ items: [], servers: [], count: 0 })
    if (url === "/api/requests/tags?connectionId=r") return Response.json(server.catalog)
    if (url === "/api/requests") return Response.json([])
    if (url === "/api/connections") return Response.json(connections)
    if (url === "/api/requests/options?connectionId=r" || url === "/api/requests/options?connectionId=s")
      return Response.json(choices)
    if (url !== "/api/requests/rules") throw new Error(`Unexpected request ${url}`)
    if (init?.method === "PUT") {
      const rules: RequestRule[] = JSON.parse(String(init.body))
      server.writes.push(rules)
      if (new Headers(init.headers).get("Request-Rules-Revision") !== server.revision)
        return Response.json({ error: "Rules changed in another tab" }, { status: 412 })
      if (server.conflict) return Response.json({ error: "Destination changed" }, { status: 409 })
      server.revision = String(server.writes.length)
      server.rules = rules.map(rule => ({
        ...rule,
        arrGeneration: rule.arrGeneration ?? 5,
        originalLanguage: rule.originalLanguage.toLowerCase(),
      }))
    }
    return Response.json(server.rules, { headers: { "Request-Rules-Revision": server.revision } })
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={createAppRouter(createMemoryHistory({ initialEntries: ["/requests"] }), client)} />
    </QueryClientProvider>
  )
  await screen.findByRole("button", { name: "Request rules" })
  expect(server.paths).not.toContain("/api/requests/rules")
  fireEvent.click(button("Request rules"))
  await screen.findByRole("button", { name: "Add rule" })
  return server
}

test("editing and reordering preserve saved destinations, including generation zero and non-anime TV", async () => {
  const server = await openRules([movie, series])
  change(row(1).getByLabelText("Rule name"), "Cinema")
  fireEvent.click(row(2).getByRole("button", { name: "Move up" }))
  change(await row(1).findByLabelText("Quality profile"), "9")
  fireEvent.click(button("Save rules"))
  await screen.findByRole("button", { name: "Reload rules" })
  expect(server.writes).toEqual([
    [
      { ...series, qualityProfileId: 9 },
      { ...movie, name: "Cinema" },
    ],
  ])
  server.rules = [{ ...movie, name: "Elsewhere" }]
  fireEvent.click(button("Reload rules"))
  await screen.findByDisplayValue("Elsewhere")
  fireEvent.click(button("Remove"))
  fireEvent.click(button("Save rules"))
  await waitFor(() => expect(server.writes.at(-1)).toEqual([]))
  fireEvent.click(await screen.findByRole("button", { name: "Back to requests" }))
  expect(await screen.findByRole("button", { name: "Request rules" })).toBeTruthy()
})

test("a new TV rule inherits anime defaults and uses the normalized save response for subsequent edits", async () => {
  const server = await openRules([])
  fireEvent.click(button("Add rule"))
  expect(screen.queryByLabelText("Anime")).toBeNull()
  change(screen.getByLabelText("Rule name"), "Japan")
  change(screen.getByLabelText("Original language"), "JA")
  change(screen.getByLabelText("Media type"), "tv")
  change(screen.getByLabelText("Anime"), "true")
  expect(screen.queryByRole("option", { name: "Cinema" })).toBeNull()
  change(screen.getByLabelText("Sonarr connection"), "s")
  await screen.findByLabelText("Root folder")
  fireEvent.click(button("Save rules"))
  await screen.findByDisplayValue("ja")
  const added = {
    name: "Japan",
    kind: "tv",
    originalLanguage: "JA",
    anime: true,
    connectionId: "s",
    qualityProfileId: 0,
    rootFolderPath: "",
  }
  expect(server.writes).toEqual([[added]])
  change(screen.getByLabelText("Root folder"), "/anime")
  fireEvent.click(button("Save rules"))
  await waitFor(() => expect(server.revision).toBe("2"))
  await waitFor(() =>
    expect(server.writes[1]).toEqual([{ ...added, originalLanguage: "ja", arrGeneration: 5, rootFolderPath: "/anime" }])
  )
})

test("deleted and replaced connections need explicit reselection before saving", async () => {
  const server = await openRules([
    { ...movie, connectionId: "deleted", destinationChanged: true },
    { ...series, destinationChanged: true, qualityProfileId: 9, rootFolderPath: "/anime" },
  ])
  expect(row(1).getByRole("alert").textContent).toContain("deleted")
  expect(row(2).getByRole("alert").textContent).toContain("TV")
  expect(server.paths.some(url => url.includes("/options?"))).toBe(false)
  change(row(2).getByLabelText("Rule name"), "New TV")
  fireEvent.click(button("Save rules"))
  expect(server.writes).toEqual([])
  fireEvent.click(row(1).getByRole("button", { name: "Remove" }))
  change(screen.getByLabelText("Sonarr connection"), "s")
  fireEvent.click(button("Save rules"))
  await waitFor(() =>
    expect(server.writes).toEqual([
      [
        {
          name: "New TV",
          kind: "tv",
          originalLanguage: "ko",
          anime: false,
          connectionId: "s",
          qualityProfileId: 0,
          rootFolderPath: "",
        },
      ],
    ])
  )
})

test("missing options stay visible until corrected and switching to movies clears TV fields", async () => {
  const server = await openRules([{ ...series, qualityProfileId: 81, rootFolderPath: "/removed" }])
  const warning = await screen.findByRole("alert")
  expect(warning.textContent).toContain("81")
  expect(warning.textContent).toContain("/removed")
  change(screen.getByLabelText("Quality profile"), "")
  change(screen.getByLabelText("Root folder"), "")
  expect(screen.queryByRole("alert")).toBeNull()
  change(screen.getByLabelText("Media type"), "movie")
  change(screen.getByLabelText("Radarr connection"), "r")
  fireEvent.click(button("Save rules"))
  await waitFor(() =>
    expect(server.writes[0]).toEqual([
      {
        name: "Korean TV",
        kind: "movie",
        originalLanguage: "ko",
        connectionId: "r",
        qualityProfileId: 0,
        rootFolderPath: "",
      },
    ])
  )
})

test("a replacement during editing keeps the draft and marks only the changed destination for reselection", async () => {
  const server = await openRules([movie, series])
  change(row(1).getByLabelText("Rule name"), "All films")
  server.conflict = true
  server.rules = [{ ...movie, destinationChanged: true }, series]
  fireEvent.click(button("Save rules"))
  await row(1).findByRole("alert")
  expect(row(1).getByDisplayValue("All films")).toBeTruthy()
  expect(row(2).queryByRole("alert")).toBeNull()
  server.conflict = false
  change(row(1).getByLabelText("Radarr connection"), "r")
  fireEvent.click(button("Save rules"))
  await waitFor(() => expect(server.revision).toBe("2"))
  await waitFor(() =>
    expect(server.writes[1]).toEqual([
      {
        name: "All films",
        kind: "movie",
        originalLanguage: "",
        connectionId: "r",
        qualityProfileId: 0,
        rootFolderPath: "",
      },
      series,
    ])
  )
})

test("an unrestricted TV rule reports a broken anime default only while it can match anime", async () => {
  await openRules([{ ...series, anime: undefined }], {
    ...options,
    defaults: { ...options.defaults, anime: { qualityProfileId: 0, rootFolderPath: "/retired" } },
  })
  expect((await screen.findByRole("alert")).textContent).toContain("/retired")
  change(screen.getByLabelText("Anime"), "false")
  expect(screen.queryByRole("alert")).toBeNull()
  change(screen.getByLabelText("Anime"), "true")
  expect(screen.getByRole("alert").textContent).toContain("/retired")
  change(screen.getByLabelText("Root folder"), "/anime")
  expect(screen.queryByRole("alert")).toBeNull()
})

test("saving a stale draft cannot undo a newer save, even after the conflict refresh", async () => {
  const server = await openRules([movie])
  change(row(1).getByLabelText("Rule name"), "Draft")
  server.revision = "second"
  server.rules = [{ ...movie, name: "Saved elsewhere" }]
  for (const name of ["Draft", "Draft again"]) {
    change(row(1).getByLabelText("Rule name"), name)
    fireEvent.click(button("Save rules"))
    await screen.findByText("Rules changed in another tab")
    expect(screen.getByDisplayValue(name)).toBeTruthy()
    expect(server.rules[0].name).toBe("Saved elsewhere")
  }
  fireEvent.click(button("Discard changes"))
  await screen.findByDisplayValue("Saved elsewhere")
})

test("rule tags keep their label and generation until the owner replaces an unavailable tag", async () => {
  const saved = { ...movie, tags: [{ id: 1, label: "cinema" }] }
  const server = await openRules([saved])
  change(row(1).getByLabelText("Rule name"), "New name")
  expect(server.paths.some(path => path.includes("/tags?"))).toBe(false)
  fireEvent.click(button("Choose tags"))
  await screen.findByLabelText("Add tag")
  server.conflict = true
  server.catalog.tags[0].label = "archive"
  fireEvent.click(button("Save rules"))
  await screen.findByText("cinema (unavailable)")
  await screen.findByRole("alert")
  expect(server.writes).toEqual([[{ ...saved, name: "New name" }]])
  fireEvent.click(button("Remove tag cinema"))
  change(screen.getByLabelText("Add tag"), "1")
  server.conflict = false
  fireEvent.click(button("Save rules"))
  await screen.findByRole("button", { name: "Reload rules" })
  expect(server.writes[1]).toEqual([{ ...movie, name: "New name", tags: [{ id: 1, label: "archive" }] }])
})

test("a new rule pins tags to generation zero and resets them on a change of media type", async () => {
  const server = await openRules([])
  fireEvent.click(button("Add rule"))
  change(screen.getByLabelText("Rule name"), movie.name)
  change(screen.getByLabelText("Radarr connection"), "r")
  fireEvent.click(button("Choose tags"))
  change(await screen.findByLabelText("Add tag"), "1")
  change(screen.getByLabelText("Rule name"), "Edited")
  expect(server.paths.filter(path => path.includes("/tags?"))).toEqual(["/api/requests/tags?connectionId=r"])
  fireEvent.click(button("Save rules"))
  await screen.findByRole("button", { name: "Reload rules" })
  expect(server.writes).toEqual([[{ ...movie, name: "Edited", tags: [{ id: 1, label: "cinema" }] }]])
  change(screen.getByLabelText("Media type"), "tv")
  change(screen.getByLabelText("Sonarr connection"), "s")
  fireEvent.click(button("Save rules"))
  await waitFor(() =>
    expect(server.writes[1]).toEqual([
      { name: "Edited", kind: "tv", originalLanguage: "", connectionId: "s", qualityProfileId: 0, rootFolderPath: "" },
    ])
  )
})
