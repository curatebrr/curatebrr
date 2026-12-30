import { QueryClient } from "@tanstack/react-query"
import { afterEach, expect, test, vi } from "vitest"
import { ownerGroups, radarr } from "@/test/groups"
import { features, liveQueries, type Group, groupKey, type GroupResponse, installGroups, readGroups } from "./groups"
import { fetchWithSources, outsideSources } from "./outside-sources"

afterEach(() => vi.unstubAllGlobals())

function response(configured: boolean) {
  return Response.json(radarr(configured), {
    headers: { "Curatebrr-Sources": configured ? "selected,tmdbApi,tmdbImages" : "selected" },
  })
}

test("an open tab drops cached titles and follows provider restarts without an edit", async () => {
  const client = new QueryClient()
  installGroups(client, radarr(true))
  const landing = () => features(client.getQueryData<GroupResponse>(groupKey)).landing
  expect(landing()).toBe("/discover")
  client.setQueryData(["discover"], { rows: ["old"] })
  vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(response(false)).mockResolvedValueOnce(response(true)))
  await readGroups(client)
  expect(landing()).toBe("/search")
  expect(client.getQueryData(["discover"])).toBeUndefined()
  await readGroups(client)
  expect(landing()).toBe("/discover")
})

test("a late read cannot undo a newer owner view even when the newer view was unchanged", async () => {
  const client = new QueryClient()
  vi.stubGlobal("fetch", async () => response(false))
  await readGroups(client)
  let finish!: (response: Response) => void
  const slow = new Promise<Response>(resolve => {
    finish = resolve
  })
  vi.stubGlobal("fetch", () => slow)
  const reading = readGroups(client)
  installGroups(client, radarr(false))
  finish(response(true))
  await reading
  expect(features(client.getQueryData<GroupResponse>(groupKey)).discover).toBe(false)
  expect(outsideSources().allows("tmdbImages")).toBe(false)
})

test("a waiting settings reader receives its own error when the recovery read is unauthorized", async () => {
  const client = new QueryClient()
  const fetch = vi
    .fn()
    .mockResolvedValueOnce(response(false))
    .mockResolvedValueOnce(new Response(null, { status: 409 }))
    .mockResolvedValueOnce(new Response(null, { status: 401 }))
  vi.stubGlobal("fetch", fetch)
  const reading = readGroups(client)
  const saving = readGroups(client, JSON.stringify({ settings: radarr(false).settings, version: "saved" }))
  await expect(saving).rejects.toThrow("Settings changed elsewhere")
  await expect(reading).rejects.toMatchObject({ status: 401 })
  expect(fetch.mock.calls.map(([, init]) => init.method ?? "GET")).toEqual(["GET", "PUT", "GET"])
})

test("a group response cannot reopen artwork after a newer catalog response disabled it", async () => {
  const client = new QueryClient()
  let finish!: (response: Response) => void
  const slow = new Promise<Response>(resolve => {
    finish = resolve
  })
  vi.stubGlobal(
    "fetch",
    vi.fn().mockReturnValueOnce(slow).mockResolvedValueOnce(response(false)).mockResolvedValueOnce(response(false))
  )
  const reading = readGroups(client)
  await fetchWithSources("/api/discover")
  finish(response(true))
  await reading
  expect(features(client.getQueryData<GroupResponse>(groupKey)).landing).toEqual("/search")
  expect(outsideSources().allows("tmdbImages")).toBe(false)
})

test.each([0, 1, 2, 3, 4, 5, 6, 7])("owner screens and live reads follow resolved groups for mask %i", mask => {
  const data = ownerGroups()
  data.resolved.recentlyAdded = {}
  const [requests, playback, refreshes] = [1, 2, 4].map(bit => !!(mask & bit))
  for (const [group, ready] of Object.entries({ requests, playback, refreshes })) {
    if (!ready) data.resolved.groups[group as Group].state = "off"
  }
  const f = features(data)
  expect(f.screens).toEqual({
    home: requests || playback,
    discover: requests,
    search: requests,
    requests,
    watching: playback,
    stats: playback,
    viewers: playback,
    activity: refreshes,
    mismatches: refreshes,
    servers: !!mask,
    connections: true,
    account: true,
    movie: !!mask,
    tv: !!mask,
    artist: !!mask,
    missing: true,
  })
  const messages = liveQueries(data, "message")
  expect(messages(["discover"])).toBe(requests)
  expect(messages(["requests", "list", "tmdb:42"])).toBe(requests)
  expect(messages(["requests", "options"])).toBe(false)
  expect(messages(["ui", "activity"])).toBe(refreshes)
  expect(messages(["ui", "title-refresh"])).toBe(refreshes)
  expect(messages(["ui", "title-watch"])).toBe(playback)
  expect(liveQueries(data, "streams")(["streams"])).toBe(playback)
  expect(messages(["ui", "connections"])).toBe(!!mask)
})
