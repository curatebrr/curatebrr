import { ownerGroups } from "@/test/groups"
import { GroupContext } from "@/lib/groups"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { ApprovalQueue, HouseholdAccounts } from "@/components/household-admin"
import type { Approval, HouseholdSource, Requester } from "@/lib/approvals"

vi.mock("@tanstack/react-router", () => ({ useRouter: () => ({}), useNavigate: () => vi.fn() }))

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const account: Requester = {
  id: "guest",
  username: "Alex",
  enabled: true,
  movies: true,
  tv: true,
  autoMovies: false,
  autoTV: false,
}
const rule = { id: 1, label: "household" }
const manual = { id: 2, label: "custom" }
const pending: Approval = {
  id: "ask",
  requesterId: "guest",
  kind: "tv",
  title: "Northbound",
  seasons: [0, 1],
  allSeasons: false,
  state: "pending",
  revision: 1,
  reason: "",
  automatic: false,
  edits: { overrideConnectionId: "", qualityProfileId: 0, rootFolderPath: "", tagConnectionId: "" },
  destination: {
    connectionId: "shows",
    generation: 0,
    qualityProfileId: 7,
    rootFolderPath: "/shows",
    reason: "Standard TV rule",
    needsReview: false,
    managed: false,
    tags: [rule],
  },
}

function setup(view: "queue" | "accounts", initial: Approval = pending) {
  const server = {
    writes: [] as [string, unknown][],
    queue: [initial],
    accounts: view === "queue" ? [account] : ([] as Requester[]),
    sources: { movie: { connectionId: "cinema", arrGeneration: 1 } } as Record<string, HouseholdSource>,
    fail: false,
  }
  vi.stubGlobal("fetch", async (path: string, init: RequestInit) => {
    if (init.body) {
      const body = JSON.parse(String(init.body))
      server.writes.push([path, body])
      if (server.fail) return Response.json({ error: "private backend details" }, { status: 409 })
      if (path.startsWith("/api/auth/requesters")) {
        const { password, ...grants } = body
        server.accounts = [{ ...account, ...grants }]
        return Response.json(server.accounts[0])
      }
      if (path.startsWith("/api/requests/sources/")) {
        server.sources[path.split("/").at(-1) || ""] = body
        return Response.json(server.sources)
      }
      if (path.endsWith("/review")) {
        const destination = {
          ...initial.destination,
          qualityProfileId: 9,
          rootFolderPath: "/anime",
          tags: [rule, manual],
        }
        server.queue = [{ ...initial, edits: body.edits, revision: initial.revision + 1, destination }]
        return Response.json(server.queue[0])
      }
      server.queue = []
      return Response.json({ ...initial, state: path.endsWith("/decline") ? "declined" : "approved" })
    }
    if (path === "/api/auth/requesters") return Response.json(server.accounts)
    if (path === "/api/requests/sources") return Response.json(server.sources)
    if (path === "/api/requests/approvals") return Response.json(server.queue)
    if (path === "/api/connections")
      return Response.json(
        [
          { id: "shows", name: "Series", kind: "sonarr" },
          { id: "other", name: "More TV", kind: "sonarr" },
          { id: "cinema", name: "Cinema", kind: "radarr" },
        ].map(item => ({
          ...item,
          arrGeneration: 0,
          url: "",
          profileId: "",
          webhookURL: "",
          webhookCredentialsSet: false,
          pathMapping: { from: "", to: "" },
          libraries: [],
          selectedLibraries: [],
        }))
      )
    if (path.startsWith("/api/requests/options?"))
      return Response.json({
        qualityProfiles: [
          { id: 7, name: "Everyday" },
          { id: 9, name: "Animation" },
        ],
        rootFolders: [
          { id: 1, path: "/shows" },
          { id: 2, path: "/anime" },
        ],
        defaults: { qualityProfileId: 7, rootFolderPath: "/shows" },
      })
    if (path.startsWith("/api/requests/tags?")) return Response.json({ arrGeneration: 0, tags: [rule, manual] })
    throw new Error("Unexpected path")
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <GroupContext.Provider value={ownerGroups({ cinema: "radarr", shows: "sonarr", other: "sonarr" })}>
      <QueryClientProvider client={client}>
        {view === "queue" ? <ApprovalQueue /> : <HouseholdAccounts />}
      </QueryClientProvider>
    </GroupContext.Provider>
  )
  return Object.assign(server, { refresh: () => client.invalidateQueries() })
}

function click(name: string) {
  fireEvent.click(screen.getByRole("button", { name }))
}
function change(element: HTMLElement, value: string) {
  fireEvent.change(element, { target: { value } })
}

test("creation requires independent grants, revoking TV clears its opt-in and disabling keeps movie access settings", async () => {
  const server = setup("accounts")
  click("Add requester")
  change(screen.getByLabelText("Username"), "Alex")
  change(screen.getByLabelText(/Password/), "long enough password")
  const toggle = (name: string) => fireEvent.click(screen.getByRole("switch", { name }))
  toggle("Allow movie requests")
  toggle("Allow TV requests")
  toggle("Auto-approve TV")
  click("Create account")
  await screen.findByRole("button", { name: "Edit access" })
  expect(server.writes[0]).toEqual([
    "/api/auth/requesters",
    {
      username: "Alex",
      password: "long enough password",
      enabled: true,
      movies: true,
      tv: true,
      autoMovies: false,
      autoTV: true,
    },
  ])
  click("Edit access")
  toggle("Allow TV requests")
  toggle("Auto-approve movies")
  click("Save changes")
  await screen.findByRole("button", { name: "Edit access" })
  click("Edit access")
  click("Disable account")
  await screen.findByRole("button", { name: "Edit access" })
  const grants = { movies: true, tv: false, autoMovies: true, autoTV: false }
  expect(server.writes.slice(1)).toEqual([
    ["/api/auth/requesters/guest", { enabled: true, ...grants }],
    ["/api/auth/requesters/guest", { enabled: false, ...grants }],
  ])
})

test("a sole replacement never inherits the old default and an explicit selection binds generation zero", async () => {
  const server = setup("accounts")
  const movies = await screen.findByRole("combobox", { name: "Movie source" })
  expect(within(movies).getByRole("option", { selected: true }).textContent).toBe("Unavailable")
  expect(server.writes).toHaveLength(0)
  change(movies, "cinema")
  click("Save movie source")
  await waitFor(() =>
    expect(server.writes).toEqual([["/api/requests/sources/movie", { connectionId: "cinema", arrGeneration: 0 }]])
  )
})

test("review keeps rule tags out of overrides and requires confirmation of the returned revision", async () => {
  const server = setup("queue")
  fireEvent.click(await screen.findByRole("button", { name: "Review request" }))
  await screen.findByText("Everyday")
  change(screen.getByLabelText("Private note"), "Reviewed scope")
  click("Edit destination")
  change(await screen.findByLabelText("Quality profile"), "9")
  change(screen.getByLabelText("Root folder"), "/anime")
  click("Choose tags")
  const tags = await screen.findByLabelText("Add tag")
  expect(within(tags).queryByRole("option", { name: "household" })).toBeNull()
  change(tags, "2")
  click("Review changes")
  await screen.findByText("Animation")
  expect(server.writes).toEqual([
    [
      "/api/requests/approvals/ask/review",
      {
        revision: 1,
        edits: {
          overrideConnectionId: "",
          qualityProfileId: 9,
          rootFolderPath: "/anime",
          tagConnectionId: "shows",
          tagGeneration: 0,
          tags: [manual],
        },
      },
    ],
  ])
  fireEvent.click(await screen.findByRole("button", { name: "Confirm approval" }))
  await screen.findByText("0 pending")
  expect(server.writes[1]).toEqual(["/api/requests/approvals/ask/approve", { revision: 2, reason: "Reviewed scope" }])
})

test("changing servers clears previous tags, profile and folder even with matching IDs", async () => {
  const server = setup("queue", {
    ...pending,
    edits: {
      ...pending.edits,
      qualityProfileId: 7,
      rootFolderPath: "/shows",
      tags: [manual],
      tagConnectionId: "shows",
      tagGeneration: 0,
    },
  })
  fireEvent.click(await screen.findByRole("button", { name: "Review request" }))
  click("Edit destination")
  change(screen.getByRole("combobox", { name: "Destination" }), "other")
  click("Review changes")
  await waitFor(() =>
    expect(server.writes).toEqual([
      [
        "/api/requests/approvals/ask/review",
        { revision: 1, edits: { ...pending.edits, overrideConnectionId: "other" } },
      ],
    ])
  )
})

test("a failed recovery stays open, hides backend errors and cannot be declined", async () => {
  const server = setup("queue", { ...pending, state: "approving", revision: 2, reason: "Keep original settings" })
  server.fail = true
  fireEvent.click(await screen.findByRole("button", { name: "Review request" }))
  expect(screen.queryByRole("button", { name: "Decline" })).toBeNull()
  click("Retry approval")
  await screen.findByRole("alert")
  expect(screen.queryByText(/private backend/)).toBeNull()
  expect(server.writes).toEqual([
    ["/api/requests/approvals/ask/approve", { revision: 2, reason: "Keep original settings" }],
  ])
})

test("a live revision change interrupts an edit until the owner reviews the new settings", async () => {
  const server = setup("queue")
  fireEvent.click(await screen.findByRole("button", { name: "Review request" }))
  click("Edit destination")
  change(await screen.findByLabelText("Root folder"), "/anime")
  server.queue = [{ ...pending, revision: 4, destination: { ...pending.destination, rootFolderPath: "/new" } }]
  await server.refresh()
  await waitFor(() => expect(screen.queryByLabelText("Root folder")).toBeNull())
  expect(screen.queryByRole("button", { name: "Confirm approval" })).toBeNull()
  click("Review changes")
  await screen.findByText("/new")
  expect(server.writes).toHaveLength(0)
  click("Confirm approval")
  await screen.findByText("0 pending")
  expect(server.writes).toEqual([["/api/requests/approvals/ask/approve", { revision: 4, reason: "" }]])
})

test("revoking a grant prevents approval while still allowing a private decline", async () => {
  const server = setup("queue")
  server.accounts = [{ ...account, tv: false }]
  fireEvent.click(await screen.findByRole("button", { name: "Review request" }))
  click("Approve")
  change(screen.getByLabelText("Private note"), "Waiting for permission")
  click("Decline")
  await screen.findByText("0 pending")
  expect(server.writes).toEqual([
    ["/api/requests/approvals/ask/decline", { revision: 1, reason: "Waiting for permission" }],
  ])
})
