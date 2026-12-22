import { QueryClient } from "@tanstack/react-query"
import { afterEach, expect, test, vi } from "vitest"
import { ownerGroups } from "@/test/groups"
import { features, groupKey, type GroupResponse, installGroups, readGroups } from "./groups"
import { outsideSources } from "./outside-sources"

afterEach(() => vi.unstubAllGlobals())

function radarr(configured: boolean) {
  const data = ownerGroups()
  data.kinds = { radarr: "radarr" }
  const { groups } = data.resolved
  groups.playback.state = groups.refreshes.state = "off"
  groups.requests.connections = { radarr: true }
  data.resolved.recentlyAdded = {}
  data.resolved.albumDiscovery = false
  data.resolved.videoDiscovery = configured
  groups.requests.options.discover = data.resolved.sources.tmdbApi = configured ? "ready" : "needsSetup"
  return data
}

function response(configured: boolean) {
  return Response.json(radarr(configured), {
    headers: { "Curatebrr-Sources": configured ? "selected,tmdbApi" : "selected" },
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
  installGroups(client, radarr(false))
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
  expect(outsideSources().allows("tmdbApi")).toBe(false)
})
