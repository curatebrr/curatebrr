import { afterEach, expect, test, vi } from "vitest"
import { decideRequest, saveHouseholdSource, updateRequester, type Approval } from "@/lib/approvals"

afterEach(() => vi.unstubAllGlobals())

test("review sends only manual tags and explicit overrides, then confirms the returned revision", async () => {
  const manual = { id: 2, label: "Manual" }
  const edits = {
    overrideConnectionId: "",
    qualityProfileId: 0,
    rootFolderPath: "",
    tagConnectionId: "movies",
    tagGeneration: 0,
    tags: [manual],
  }
  const pending: Approval = {
    id: "ask",
    requesterId: "guest",
    title: "Snow",
    kind: "movie",
    revision: 1,
    state: "pending",
    automatic: false,
    reason: "",
    allSeasons: false,
    edits,
    destination: {
      generation: 0,
      connectionId: "movies",
      qualityProfileId: 5,
      rootFolderPath: "/movies",
      reason: "Rule",
      managed: false,
      needsReview: false,
      tags: [manual, { id: 3, label: "Rule" }],
    },
  }
  const fetch = vi
    .fn()
    .mockResolvedValueOnce(Response.json({ ...pending, revision: 2 }))
    .mockResolvedValueOnce(Response.json({ ...pending, state: "approved", revision: 3 }))
  vi.stubGlobal("fetch", fetch)
  const preview = await decideRequest(pending, { action: "review", edits: pending.edits })
  await decideRequest(preview, { action: "approve", reason: "Checked" })
  expect(fetch.mock.calls.map(([path, init]) => [path, JSON.parse(init.body)])).toEqual([
    ["/api/requests/approvals/ask/review", { revision: 1, edits }],
    ["/api/requests/approvals/ask/approve", { revision: 2, reason: "Checked" }],
  ])
})

test("account updates send only grants and the source selection preserves generation zero", async () => {
  const grants = { enabled: true, movies: false, tv: true, autoMovies: false, autoTV: false }
  const account = { id: "reader", username: "guest", ...grants }
  const tv = { connectionId: "shows", arrGeneration: 0 }
  const fetch = vi.fn().mockResolvedValueOnce(Response.json(account)).mockResolvedValueOnce(Response.json({ tv }))
  vi.stubGlobal("fetch", fetch)
  await updateRequester(account.id, account)
  await saveHouseholdSource("tv", tv)
  expect(fetch.mock.calls.map(([path, init]) => [path, JSON.parse(init.body)])).toEqual([
    ["/api/auth/requesters/reader", grants],
    ["/api/requests/sources/tv", tv],
  ])
})
