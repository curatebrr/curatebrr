import { ownerGroups } from "@/test/groups"
import { GroupContext } from "@/lib/groups"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { createMemoryHistory, RouterContextProvider } from "@tanstack/react-router"
import { fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { RequestDialog } from "@/components/request-dialog"
import { createAppRouter } from "@/router"

afterEach(() => vi.unstubAllGlobals())

const source = {
  id: "source",
  name: "Movies",
  kind: "radarr",
  url: "http://movies",
  webhookURL: "",
  webhookCredentialsSet: false,
  profileId: "",
  pathMapping: { from: "", to: "" },
  libraries: [],
  selectedLibraries: [],
}
const destination = { ...source, id: "destination", name: "World cinema" }
const movie = {
  id: 0,
  tmdbId: 42,
  imdbId: "",
  title: "A film",
  titleSlug: "a-film",
  year: 2026,
  overview: "",
  hasFile: false,
}
const preview = {
  connectionId: destination.id,
  reason: "Rule 1 · French cinema · fr",
  originalLanguage: "fr",
  managed: false,
  routeToken: "first",
  qualityProfileId: 5,
  rootFolderPath: "/cinema",
  options: {
    qualityProfiles: [
      { id: 5, name: "HD" },
      { id: 6, name: "4K" },
    ],
    rootFolders: [{ id: 1, path: "/cinema" }],
    defaults: { qualityProfileId: 5, rootFolderPath: "/cinema" },
  },
}
const identity = { connectionId: source.id, tmdbId: movie.tmdbId }
function openDialog(
  resolve: (input: Record<string, unknown>) => unknown,
  connections = [source, destination],
  firstLookup?: Response,
  { inCollection = () => false, saved = [] }: { inCollection?: () => boolean; saved?: unknown[] } = {}
) {
  const catalog = {
    arrGeneration: 0,
    tags: [
      { id: 1, label: "pinned" },
      { id: 3, label: "weekend" },
    ],
  }
  const previews: unknown[] = []
  const submissions: unknown[] = []
  const reads: string[] = []
  vi.stubGlobal("fetch", async (path: string, init?: RequestInit) => {
    if (init?.method === "POST") {
      const input = JSON.parse(String(init.body))
      if (path === "/api/requests/preview") {
        previews.push(input)
        const result = resolve(input)
        return result instanceof Response ? result : Response.json(result)
      }
      if (path === "/api/requests") {
        submissions.push(input)
        return Response.json({ error: "Destination changed" }, { status: submissions.length === 1 ? 409 : 400 })
      }
    }
    reads.push(path)
    if (path.startsWith("/api/requests/tags?")) return Response.json(catalog)
    if (path === "/api/connections") return Response.json(connections)
    if (path === "/api/requests?identity=tmdb%3A42") return Response.json(saved)
    if (path === "/api/requests/saved") return Response.json(saved[0])
    if (path.startsWith("/api/requests/search?")) {
      if (firstLookup && path.includes("connectionId=source")) return firstLookup
      return Response.json([movie])
    }
    if (path.startsWith("/api/requests/collection?"))
      return Response.json({
        tmdbId: 9,
        name: "Trilogy",
        posterUrl: "",
        monitored: false,
        parts: [{ tmdbId: 42, title: movie.title, year: 2026, posterUrl: "", managed: inCollection() }],
      })
    throw new Error(`Unexpected request ${path}`)
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <RouterContextProvider router={createAppRouter(createMemoryHistory())}>
      <GroupContext.Provider value={ownerGroups({ source: "radarr", destination: "radarr" })}>
        <QueryClientProvider client={client}>
          <RequestDialog kind="movie" id={movie.tmdbId} connectionId={source.id} onClose={() => {}} />
        </QueryClientProvider>
      </GroupContext.Provider>
    </RouterContextProvider>
  )
  return { previews, submissions, reads, catalog }
}

test("a changed destination and a live 409 refresh each require confirmation and a separate submit", async () => {
  const { previews, submissions, reads } = openDialog(input =>
    input.live
      ? { ...preview, connectionId: source.id, reason: "Already managed here", managed: true, routeToken: "live" }
      : preview
  )
  await screen.findByText(preview.reason)
  expect(previews).toEqual([identity])
  expect(reads.filter(path => path.startsWith("/api/requests/"))).toEqual([
    expect.stringMatching(/^\/api\/requests\/search\?/),
  ])
  const submit = () => screen.getByRole("button", { name: "Request movie" })
  expect(submit()).toHaveProperty("disabled", true)
  expect(screen.getByText(destination.name, { selector: "strong" })).toBeTruthy()
  fireEvent.click(screen.getByRole("button", { name: "Confirm destination" }))
  expect(submissions).toHaveLength(0)
  fireEvent.click(submit())
  await screen.findByText("Already managed here")
  expect(previews).toEqual([identity, { ...identity, live: true }])
  expect(submissions).toEqual([{ ...identity, routeToken: "first" }])
  expect(submit()).toHaveProperty("disabled", true)
  expect(screen.getByRole("combobox", { name: "Radarr connection" })).toHaveProperty("disabled", false)
  fireEvent.click(screen.getByRole("button", { name: "Confirm destination" }))
  expect(submissions).toHaveLength(1)
  fireEvent.click(submit())
  await screen.findByRole("alert")
  expect(submissions[1]).toEqual({ ...identity, routeToken: "live" })
})

test("a broken rule can be overridden with the original connection and only the edited profile", async () => {
  const { previews, submissions } = openDialog(
    input => ({
      ...preview,
      connectionId: source.id,
      originalLanguage: "",
      qualityProfileId: input.qualityProfileId ?? 5,
      reason: input.overrideConnectionId ? "Owner override" : "Rule 1 · Films",
      problem: input.overrideConnectionId ? undefined : "The connection was replaced.",
      routeToken: input.overrideConnectionId ? "override" : "",
    }),
    [source]
  )
  await screen.findByRole("alert")
  expect(screen.getByText(/Original language · Unknown/)).toBeTruthy()
  const submit = () => screen.getByRole("button", { name: "Request movie" })
  expect(submit()).toHaveProperty("disabled", true)
  fireEvent.change(screen.getByRole("combobox", { name: "Radarr connection" }), { target: { value: source.id } })
  await screen.findByText("Owner override")
  fireEvent.change(screen.getByLabelText("Quality profile"), { target: { value: "6" } })
  await waitFor(() => expect(submit()).toHaveProperty("disabled", false))
  const override = { ...identity, overrideConnectionId: source.id }
  const settings = { ...override, qualityProfileId: 6 }
  expect(previews).toEqual([identity, override, settings])
  fireEvent.click(submit())
  await screen.findByRole("button", { name: "Confirm destination" })
  expect(submissions).toEqual([{ ...settings, routeToken: "override" }])
})

test("a collection reads artwork on its resolved Radarr and retains managed titles on their own connection", async () => {
  const { reads, submissions } = openDialog(input => ({
    ...preview,
    collection: { tmdbId: 9, name: "Trilogy" },
    parts: input.collectionId
      ? [{ tmdbId: 42, connectionId: source.id, managed: true, originalLanguage: "", reason: "Already managed here" }]
      : undefined,
    problem: input.collectionId ? "Collection movies have different destinations." : undefined,
  }))
  fireEvent.click(await screen.findByRole("radio", { name: "Trilogy" }))
  await screen.findByText("In Movies")
  expect(screen.getByText("Already managed here")).toBeTruthy()
  expect(reads.filter(path => path.startsWith("/api/requests/collection?"))).toEqual([
    "/api/requests/collection?connectionId=destination&id=9",
  ])
  expect(screen.getByRole("button", { name: "Monitor collection" })).toHaveProperty("disabled", true)
  expect(submissions).toHaveLength(0)
})

test("a failed collection preview still lets the owner request just the movie", async () => {
  openDialog(input =>
    input.collectionId
      ? Response.json({ error: "TMDB collection unavailable" }, { status: 502 })
      : { ...preview, connectionId: source.id, collection: { tmdbId: 9, name: "Trilogy" } }
  )
  fireEvent.click(await screen.findByRole("radio", { name: "Trilogy" }))
  await screen.findByText("TMDB collection unavailable. Choose this movie or try again later.")
  expect(screen.getByRole("button", { name: "Collection unavailable" })).toHaveProperty("disabled", true)
  fireEvent.click(screen.getByRole("radio", { name: "This movie" }))
  expect(screen.getByRole("button", { name: "Request movie" })).toHaveProperty("disabled", false)
})

test("a rule changing only the profile on the same Radarr still needs confirmation", async () => {
  const { submissions } = openDialog(() => ({ ...preview, connectionId: source.id, qualityProfileId: 6 }))
  await screen.findByText(preview.reason)
  expect(screen.getByLabelText("Quality profile")).toHaveProperty("value", "6")
  const submit = screen.getByRole("button", { name: "Request movie" })
  expect(submit).toHaveProperty("disabled", true)
  fireEvent.click(screen.getByRole("button", { name: "Confirm destination" }))
  expect(submit).toHaveProperty("disabled", false)
  expect(submissions).toHaveLength(0)
})

test.each(["offline", "missing"])("change lookup source when the first server is %s", async state => {
  const failed = state === "offline" ? Response.json({ error: "offline" }, { status: 502 }) : Response.json([])
  const { previews, submissions } = openDialog(() => preview, [source, destination], failed)
  const selector = await screen.findByLabelText("Radarr lookup source")
  expect(previews).toHaveLength(0)
  fireEvent.change(selector, { target: { value: destination.id } })
  await screen.findByText(preview.reason)
  expect(previews).toEqual([{ ...identity, connectionId: destination.id }])
  expect(submissions).toHaveLength(0)
})

test("an existing movie needs no new profile or folder", async () => {
  openDialog(() => ({
    ...preview,
    connectionId: source.id,
    reason: "Already managed here",
    managed: true,
    qualityProfileId: 0,
    rootFolderPath: "",
    options: undefined,
  }))
  await screen.findByText("Already managed here")
  expect(screen.queryByLabelText("Quality profile")).toBeNull()
  expect(screen.getByRole("button", { name: "Request movie" })).toHaveProperty("disabled", false)
})

test("a named choice can add a second copy while the original is managed", async () => {
  const { submissions } = openDialog(input => ({
    ...preview,
    choices: ["Living room"],
    ...(input.choice
      ? {}
      : { connectionId: source.id, reason: "Already managed here", managed: true, options: undefined }),
  }))
  await screen.findByText("Already managed here")
  fireEvent.change(screen.getByLabelText("Request choice"), { target: { value: "Living room" } })
  await screen.findByText(preview.reason)
  expect(submissions).toHaveLength(0)
  fireEvent.click(screen.getByRole("button", { name: "Confirm destination" }))
  fireEvent.click(screen.getByRole("button", { name: "Request movie" }))
  await waitFor(() => expect(submissions).toEqual([{ ...identity, choice: "Living room", routeToken: "first" }]))
})

test.each([true, false])("revisiting a profile refreshes collection membership (managed: %s)", async current => {
  let managed = true
  const { submissions, previews, reads } = openDialog(
    input => ({
      ...preview,
      qualityProfileId: input.qualityProfileId ?? 5,
      collection: { tmdbId: 9, name: "Trilogy" },
      parts: input.collectionId
        ? [{ tmdbId: 42, connectionId: destination.id, managed: false, originalLanguage: "fr", reason: preview.reason }]
        : undefined,
    }),
    [source, destination],
    undefined,
    { inCollection: () => managed }
  )
  fireEvent.click(await screen.findByRole("radio", { name: "Trilogy" }))
  await screen.findByRole("button", { name: "Monitor collection" })
  for (const [profile, present] of [
    ["6", !current],
    ["5", current],
    ["6", current],
  ] as const) {
    managed = present
    fireEvent.change(screen.getByLabelText("Quality profile"), { target: { value: profile } })
    await screen.findByRole("button", {
      name: present ? "Monitor collection" : "Request 1 movie and monitor collection",
    })
    expect(!!screen.queryByText("In World cinema")).toBe(present)
  }
  expect(previews).toHaveLength(5)
  expect(reads.filter(path => path.startsWith("/api/requests/collection?"))).toHaveLength(4)
  expect(submissions).toHaveLength(0)
})

test("same-server rule tags and explicit tags need confirmation and a renamed tag can be removed after 409", async () => {
  const rule = { id: 1, label: "pinned" }
  const explicit = { id: 3, label: "weekend" }
  const { catalog, reads, previews, submissions } = openDialog(input => ({
    ...preview,
    connectionId: source.id,
    arrGeneration: 0,
    tags: input.tags ? [rule, explicit] : [rule],
    problem: input.live && input.tags ? "Tag changed" : undefined,
    routeToken: input.live ? (input.tags ? "" : "recovered") : "first",
  }))
  const submit = () => screen.getByRole("button", { name: "Request movie" })
  const confirm = () => screen.getByRole("button", { name: "Confirm destination" })
  await screen.findByText(/Rule tags · pinned/)
  expect(submit()).toHaveProperty("disabled", true)
  fireEvent.click(confirm())
  expect(submit()).toHaveProperty("disabled", false)
  expect(reads.some(path => path.includes("/tags?"))).toBe(false)
  fireEvent.click(screen.getByRole("button", { name: "Choose tags" }))
  const select = await screen.findByLabelText("Add tag")
  expect(screen.queryByRole("option", { name: rule.label })).toBeNull()
  fireEvent.change(select, { target: { value: "3" } })
  const tagged = { ...identity, tags: [explicit], tagConnectionId: source.id, tagGeneration: 0 }
  await screen.findByRole("button", { name: "Confirm destination" })
  expect(reads.filter(path => path.includes("/tags?"))).toEqual(["/api/requests/tags?connectionId=source"])
  expect(previews).toEqual([identity, tagged])
  expect(screen.getByText("Request tags · pinned, weekend")).toBeTruthy()
  expect(submit()).toHaveProperty("disabled", true)
  fireEvent.click(confirm())
  expect(submissions).toHaveLength(0)
  catalog.tags[1].label = "renamed"
  fireEvent.click(submit())
  await screen.findByText("Tag changed")
  expect(submissions).toEqual([{ ...tagged, routeToken: "first" }])
  expect(submit()).toHaveProperty("disabled", true)
  fireEvent.click(screen.getByRole("button", { name: "Remove tag weekend" }))
  await screen.findByRole("button", { name: "Confirm destination" })
  expect(previews.at(-1)).toEqual({ ...identity, live: true })
  expect(submissions).toHaveLength(1)
  fireEvent.click(confirm())
  fireEvent.click(submit())
  await waitFor(() => expect(submissions[1]).toEqual({ ...identity, routeToken: "recovered" }))
})

test.each(["Request choice", "Radarr connection"])("changing %s discards all explicit tag fields", async field => {
  const { previews, reads } = openDialog(input => ({
    ...preview,
    choices: ["Cinema"],
    tags: input.tags,
    reason: input.tags ? "With tags" : preview.reason,
  }))
  fireEvent.click(await screen.findByRole("button", { name: "Choose tags" }))
  fireEvent.change(await screen.findByLabelText("Add tag"), { target: { value: "1" } })
  await screen.findByText("With tags")
  expect(reads).toContain("/api/requests/tags?connectionId=destination")
  expect(previews.at(-1)).toMatchObject({ tagConnectionId: destination.id })
  const choice = field === "Request choice"
  fireEvent.change(screen.getByLabelText(field), { target: { value: choice ? "Cinema" : source.id } })
  await screen.findByText(preview.reason)
  expect(previews.at(-1)).toEqual({
    ...identity,
    ...(choice ? { choice: "Cinema" } : { overrideConnectionId: source.id }),
  })
  expect(screen.queryByRole("button", { name: "Remove tag pinned" })).toBeNull()
})

test("a previously accepted movie can receive tags without overriding its profile or folder", async () => {
  const saved = [
    {
      ...identity,
      id: "saved",
      movie,
      ownerId: "owner",
      state: "accepted",
      problem: "",
      qualityProfileId: 5,
      rootFolderPath: "/cinema",
      createdAt: "",
      updatedAt: "",
    },
  ]
  const { submissions } = openDialog(
    input => ({
      ...preview,
      connectionId: source.id,
      managed: true,
      options: undefined,
      tags: input.tags,
    }),
    [source],
    undefined,
    { saved }
  )
  await screen.findByRole("button", { name: "Request accepted" })
  fireEvent.click(screen.getByRole("button", { name: "Choose tags" }))
  fireEvent.change(await screen.findByLabelText("Add tag"), { target: { value: "3" } })
  fireEvent.click(await screen.findByRole("button", { name: "Confirm destination" }))
  fireEvent.click(screen.getByRole("button", { name: "Request movie" }))
  await waitFor(() =>
    expect(submissions).toEqual([
      {
        ...identity,
        routeToken: "first",
        tags: [{ id: 3, label: "weekend" }],
        tagConnectionId: source.id,
        tagGeneration: 0,
      },
    ])
  )
})

test("a collection submits one set of explicit tags on its resolved Radarr", async () => {
  const { submissions } = openDialog(input => ({
    ...preview,
    collection: { tmdbId: 9, name: "Trilogy" },
    tags: input.tags,
    parts: input.collectionId
      ? [{ tmdbId: 42, connectionId: destination.id, managed: true, originalLanguage: "fr", reason: preview.reason }]
      : undefined,
  }))
  fireEvent.click(await screen.findByRole("radio", { name: "Trilogy" }))
  await screen.findByRole("button", { name: "Monitor collection" })
  fireEvent.click(screen.getByRole("button", { name: "Choose tags" }))
  fireEvent.change(await screen.findByLabelText("Add tag"), { target: { value: "1" } })
  fireEvent.click(await screen.findByRole("button", { name: "Confirm destination" }))
  const submit = await screen.findByRole("button", { name: "Monitor collection" })
  await waitFor(() => expect(submit).toHaveProperty("disabled", false))
  fireEvent.click(submit)
  await waitFor(() =>
    expect(submissions).toEqual([
      {
        ...identity,
        collectionId: 9,
        routeToken: "first",
        tags: [{ id: 1, label: "pinned" }],
        tagConnectionId: destination.id,
        tagGeneration: 0,
      },
    ])
  )
})

test("a rule tag renamed under the same ID needs fresh confirmation on the same destination", async () => {
  const { submissions } = openDialog(input => ({
    ...preview,
    connectionId: source.id,
    choices: ["Festival"],
    tags: [{ id: 8, label: input.choice ? "premieres" : "cinema" }],
    routeToken: input.choice ? "selected" : "automatic",
  }))
  await screen.findByText("Request tags · cinema")
  fireEvent.click(screen.getByRole("button", { name: "Confirm destination" }))
  const submit = screen.getByRole("button", { name: "Request movie" })
  expect(submit).toHaveProperty("disabled", false)
  fireEvent.change(screen.getByLabelText("Request choice"), { target: { value: "Festival" } })
  await screen.findByText("Request tags · premieres")
  expect(submit).toHaveProperty("disabled", true)
  fireEvent.click(screen.getByRole("button", { name: "Confirm destination" }))
  expect(submissions).toHaveLength(0)
  fireEvent.click(submit)
  await waitFor(() => expect(submissions).toEqual([{ ...identity, choice: "Festival", routeToken: "selected" }]))
})
