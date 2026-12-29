import { hashKey, type QueryClient } from "@tanstack/react-query"
import { createContext, useContext } from "react"
import { z } from "zod"
import { appBase, appPath } from "@/lib/app-path"
import { AuthRequestError } from "@/lib/auth-error"
import { sourceUpdate } from "@/lib/outside-sources"

const group = z.enum(["requests", "playback", "refreshes"])
const state = z.enum(["ready", "off", "needsSetup"])
const uses = z.object({
  requests: z.boolean(),
  playback: z.boolean(),
  refreshes: z.boolean(),
  recentlyAdded: z.boolean(),
  paused: z.boolean(),
})
const flags = z.record(z.string(), z.boolean())
export const groupSchema = z.object({
  version: z.string(),
  setupPending: z.boolean(),
  kinds: z.record(z.string(), z.string()),
  settings: z.object({
    groups: z.record(group, z.object({ enabled: z.boolean(), options: flags })),
    connections: z.record(z.string(), uses),
    sources: flags,
  }),
  resolved: z.object({
    groups: z.record(group, z.object({ state, options: z.record(z.string(), state), connections: flags })),
    sources: z.record(z.string(), state),
    recentlyAdded: flags,
    videoDiscovery: z.boolean(),
    albumDiscovery: z.boolean(),
    albumConfirmation: z.boolean(),
  }),
})
export type Group = z.infer<typeof group>
export type GroupResponse = z.infer<typeof groupSchema>
export type Settings = GroupResponse["settings"]
export type Uses = z.infer<typeof uses>
export const GroupContext = createContext<GroupResponse | undefined>(undefined)
export function useGroups() {
  const data = useContext(GroupContext)
  if (!data) throw new Error("Group settings unavailable")
  return data
}
export function useFeatures() {
  return features(useGroups())
}

export function features(data?: GroupResponse) {
  const resolved = data?.resolved
  const ready = (g: Group) => resolved?.groups[g].state === "ready"
  const option = (g: Group, name: string) => ready(g) && resolved?.groups[g].options[name] === "ready"
  const allows = (g: Group, id: string) => ready(g) && !!resolved?.groups[g].connections[id]
  const requests = ready("requests"),
    playback = ready("playback"),
    refreshes = ready("refreshes")
  const has = (kind: string) =>
    !!data && Object.entries(data.kinds).some(([id, k]) => k === kind && allows("requests", id))
  const movie = has("radarr"),
    tv = has("sonarr"),
    artist = has("lidarr")
  const recording = option("playback", "recording")
  const discover = option("requests", "discover")
  const recentlyAdded = !!resolved && Object.keys(resolved.recentlyAdded).length > 0
  const confirmation = option("refreshes", "confirmation"),
    comparison = option("refreshes", "comparison")
  const availability = option("requests", "availability")
  const servers = playback || refreshes || availability || recentlyAdded
  const mismatches = confirmation || comparison
  const shared = requests || playback || refreshes || recentlyAdded
  const home = recentlyAdded || discover || playback
  const multiple = [requests, playback, refreshes].filter(Boolean).length > 1
  const landing =
    multiple && home
      ? "/"
      : requests
        ? discover
          ? "/discover"
          : "/search"
        : playback
          ? "/watching"
          : refreshes
            ? "/activity"
            : recentlyAdded
              ? "/"
              : "/connections"
  return {
    anchor: option("refreshes", "anchor"),
    discord: option("refreshes", "discord"),
    requests,
    playback,
    refreshes,
    shared,
    home,
    landing,
    allows,
    movie,
    tv,
    artist,
    recording,
    discover,
    availability,
    recentlyAdded,
    servers,
    mismatches,
    screens: {
      home,
      discover,
      search: requests,
      requests,
      watching: playback,
      stats: recording,
      viewers: recording,
      activity: refreshes,
      mismatches,
      servers,
      connections: true,
      account: true,
      movie: shared,
      tv: shared,
      artist: shared,
      missing: true,
    },
    confirmation,
    comparison,
    tautulli: option("playback", "tautulli"),
    retries: option("refreshes", "retries"),
    reportOnly: option("refreshes", "reportOnly"),
    household: option("requests", "household"),
    tags: option("requests", "tags"),
    rules: option("requests", "rules"),
    videoDiscovery: resolved?.videoDiscovery ?? false,
    albumDiscovery: resolved?.albumDiscovery ?? false,
    albumConfirmation: resolved?.albumConfirmation ?? false,
    tmdb: resolved?.sources.tmdbApi === "ready",
  }
}

export type WorkspaceScreen = keyof ReturnType<typeof features>["screens"]

type Requirement = readonly [group: Group, option?: string]
const recentlyAdded = group.options.map((name): Requirement => [name, "recentlyAdded"])
const anyWork: Requirement[] = [["requests"], ["playback"], ["refreshes"], ...recentlyAdded]
const requirements: Partial<Record<WorkspaceScreen, Requirement[]>> = {
  home: [["playback"], ["requests", "discover"], ...recentlyAdded],
  discover: [["requests", "discover"]],
  search: [["requests"]],
  requests: [["requests"]],
  watching: [["playback"]],
  stats: [["playback", "recording"]],
  viewers: [["playback", "recording"]],
  activity: [["refreshes"]],
  mismatches: [
    ["refreshes", "confirmation"],
    ["refreshes", "comparison"],
  ],
  servers: [["playback"], ["refreshes"], ["requests", "availability"], ...recentlyAdded],
  movie: anyWork,
  tv: anyWork,
  artist: anyWork,
}

export function missingSetup({ resolved }: GroupResponse, screen: WorkspaceScreen) {
  const groups = new Set<Group>()
  const options = new Set<string>()
  for (const [name, option] of requirements[screen] ?? []) {
    const { state, options: states } = resolved.groups[name]
    if ((option ? states[option] : state) !== "needsSetup") continue
    if (state === "needsSetup") groups.add(name)
    else if (option) options.add(option)
  }
  return { groups: [...groups], options: groups.size ? [] : [...options] }
}

export function liveQueries(data: GroupResponse, event: "message" | "streams") {
  const f = features(data)
  return ([area, key]: readonly unknown[]) => {
    if (!f.shared || data.setupPending) return false
    if (event === "streams") {
      if (area === "streams") return f.playback
      return f.recording && (area === "plays" || area === "stats" || (area === "ui" && key === "title-watch"))
    }
    if (area === "discover") return f.screens.discover
    if (area === "requests") {
      if (key === "title") return f.requests || f.refreshes
      if (key === "artists") return f.artist
      if (key === "approvals") return f.household
      return f.requests && (key === "list" || key === "record")
    }
    if (area !== "ui") return false
    if (key === "servers") return f.screens.servers
    if (key === "mismatches") return f.screens.mismatches
    if (key === "activity" || key === "events" || key === "title-refresh") return f.refreshes
    if (key === "people" || key === "title-watch") return f.recording
    return true
  }
}

export const groupKey = ["groups"] as const
const channelName = `curatebrr-groups-${appBase}`
export function watchGroups(update: () => void, onSave = update) {
  const channel = window.BroadcastChannel && new BroadcastChannel(channelName)
  if (channel) channel.onmessage = onSave
  const visible = () => {
    if (!document.hidden) update()
  }
  window.addEventListener("visibilitychange", visible, true)
  return () => {
    channel?.close()
    window.removeEventListener("visibilitychange", visible, true)
  }
}
function notify() {
  if (!window.BroadcastChannel) return
  const channel = new BroadcastChannel(channelName)
  channel.postMessage("changed")
  channel.close()
}

export function readinessKey(data: GroupResponse) {
  return hashKey([data.version, data.resolved])
}

let sequence = 0
let installed = 0
export function groupSequence() {
  return sequence
}

let latestRead: ReturnType<typeof fetchGroups>
function startRead(client: QueryClient, body?: string) {
  latestRead = fetchGroups(client, body)
  return latestRead
}

export async function readGroups(client: QueryClient, body?: string) {
  // A reconnect can lose its turn to a save. Wait for the newer result
  // before releasing held events, without starting a competing read.
  let check = startRead(client, body)
  let result = await check
  while (!result && check !== latestRead) {
    check = latestRead
    result = await check.catch(() => undefined)
  }
  return result
}

async function fetchGroups(
  client: QueryClient,
  body?: string
): Promise<"changed" | "unchanged" | "superseded" | undefined> {
  const started = ++sequence
  const update = sourceUpdate()
  try {
    const response = await fetch(appPath("/api/groups"), {
      cache: "no-store",
      ...(body ? { method: "PUT", headers: { "Content-Type": "application/json" }, body } : {}),
    })
    if (response.status === 401) throw new AuthRequestError(401)
    if (response.status === 409) throw new Error("Settings changed elsewhere. Reopen settings before saving.")
    if (!response.ok) throw new Error("Could not load group settings.")
    const data = groupSchema.parse(await response.json())
    if (started === sequence) {
      if (!update(response.headers.get("Curatebrr-Sources") ?? "")) return readGroups(client)
      return installGroups(client, data)
    }
    if (body) return readGroups(client)
  } catch (error) {
    if (body || started === sequence) throw error
  }
  // Navigation can install newer settings during a tab return. Resume only
  // once the latest settings are known, never on a still-pending read.
  if (installed === sequence) return "superseded"
}

export function installGroups(client: QueryClient, data: GroupResponse) {
  installed = ++sequence
  const old = client.getQueryData<GroupResponse>(groupKey)
  if (old && readinessKey(old) === readinessKey(data)) return "unchanged"
  if (old)
    client.removeQueries({
      predicate: q => q.queryKey[0] !== "auth" && q.queryKey[0] !== "groups" && q.queryKey[1] !== "connections",
    })
  client.setQueryData(groupKey, data)
  return "changed"
}

export async function refreshGroups(client: QueryClient): Promise<string | undefined> {
  // A concurrent event can supersede the read after a connection write.
  // Recheck if its settings are still pending. Never repeat the write.
  if (!(await startRead(client))) return refreshGroups(client)
  notify()
  return client.getQueryData<GroupResponse>(groupKey)?.version
}
export async function saveGroups(settings: Settings, version: string, client: QueryClient) {
  await readGroups(client, JSON.stringify({ settings, version }))
  notify()
}
