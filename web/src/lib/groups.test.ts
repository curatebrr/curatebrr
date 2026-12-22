import { QueryClient } from "@tanstack/react-query"
import { afterEach, expect, test, vi } from "vitest"
import { ownerGroups } from "@/test/groups"
import { features, groupKey, type GroupResponse, installGroups, readGroups } from "./groups"
import { fetchWithSources, outsideSources } from "./outside-sources"

afterEach(() => vi.unstubAllGlobals())

function radarr(configured: boolean) {
  const data = ownerGroups()
  data.kinds = { radarr: "radarr" }
  const { groups } = data.resolved
  groups.playback.state = groups.refreshes.state = "off"
  groups.requests.connections = { radarr: true }
  data.resolved.recentlyAdded = {}
  data.resolved.sources.tmdbImages = configured ? "ready" : "off"
  data.resolved.albumDiscovery = false
  data.resolved.videoDiscovery = configured
  groups.requests.options.discover = data.resolved.sources.tmdbApi = configured ? "ready" : "needsSetup"
  return data
}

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
