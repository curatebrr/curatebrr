import { QueryClient } from "@tanstack/react-query"
import { afterEach, expect, test, vi } from "vitest"
import { householdCatalog, householdHistory, householdTitle, requestTitle } from "@/lib/household"

afterEach(() => vi.unstubAllGlobals())

const movie = { kind: "movie" as const, titleId: 42, title: "Snow" }
const receipt = { ...movie, id: "first", title: movie.title, status: "approved" }
const privateFields = {
  connectionId: "private-server",
  watch: { viewer: "private-viewer", watched: 2 },
  reason: "private-reason",
  tags: [{ id: 42, label: "private-tag" }],
}

test("requester queries keep only public fields in separate caches", async () => {
  const client = new QueryClient()
  const fetch = vi
    .fn()
    .mockResolvedValueOnce(Response.json([{ ...movie, ...privateFields }]))
    .mockResolvedValueOnce(Response.json({ ...movie, ...privateFields }))
    .mockResolvedValueOnce(Response.json([{ ...receipt, ...privateFields }]))
    .mockResolvedValueOnce(Response.json([]))
  vi.stubGlobal("fetch", fetch)
  expect(await client.fetchQuery(householdCatalog("first", "movie", "Snow & Ice"))).toEqual([movie])
  expect(await client.fetchQuery(householdTitle("first", "movie", 42))).toEqual(movie)
  expect(await client.fetchQuery(householdHistory("first"))).toEqual([receipt])
  expect(await client.fetchQuery(householdHistory("second"))).toEqual([])
  expect(client.getQueryData(householdHistory("first").queryKey)).toEqual([receipt])
  expect(JSON.stringify(client.getQueriesData({}))).not.toContain("private-")
  expect(fetch.mock.calls.map(([path]) => path)).toEqual([
    "/api/household/search?kind=movie&term=Snow+%26+Ice",
    "/api/household/title?kind=movie&titleId=42",
    "/api/household/requests",
    "/api/household/requests",
  ])
  client.clear()
})

test("a failed submission stays private and is never sent again automatically", async () => {
  const fetch = vi
    .fn()
    .mockResolvedValueOnce(Response.json({ error: "private-problem" }, { status: 503 }))
    .mockResolvedValueOnce(Response.json([{ ...receipt, ...privateFields }]))
  vi.stubGlobal("fetch", fetch)
  const input = { ...movie, ...privateFields, submissionId: "once", automatic: true }
  await expect(requestTitle(input)).rejects.toThrow(
    "Could not confirm your request. Check My requests or contact the owner."
  )
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(await requestTitle(input)).toEqual(receipt)
  for (const [path, init] of fetch.mock.calls) {
    expect(path).toBe("/api/household/requests")
    expect(JSON.parse(init.body)).toEqual({ kind: "movie", titleId: 42, submissionId: "once" })
    expect(init.cache).toBe("no-store")
  }
})
