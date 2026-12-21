import { queryOptions } from "@tanstack/react-query"
import { z } from "zod"
import { apiRequest, jsonRequest } from "@/lib/ui-api"

/** Plex and Silo have their own owner-only linking flow. */
export const accountKinds = ["plex", "silo"] as const
export type AccountKind = (typeof accountKinds)[number]
/** Profiles link for sign-in. A Silo profile link is separate from the Silo account link above. */
export const profileKinds = ["jellyfin", "emby", "silo"] as const
export type ProfileKind = (typeof profileKinds)[number]
export const kindNames: Record<AccountKind | ProfileKind, string> = {
  plex: "Plex",
  silo: "Silo",
  jellyfin: "Jellyfin",
  emby: "Emby",
}
/** The linked accounts the sign-in page offers. */
export const signInKinds: readonly AccountKind[] = ["plex"]

/** Signing in to curatebrr with a linked account, or linking an account to the signed-in user. */
export type AccountPurpose = "sign-in" | "link"

const startSchema = z.object({
  code: z.string(),
  authUrl: z.url(),
  expiresAt: z.string(),
  interval: z.number().int().positive().optional(),
})
export type AccountStart = z.infer<typeof startSchema>

const linkedViewerSchema = z.object({
  serverId: z.string(),
  serverName: z.string(),
  name: z.string(),
  viewerId: z.number().nullable(),
  serverRecorded: z.boolean(),
})
const linkedAccountSchema = z.object({
  kind: z.enum([...accountKinds, ...profileKinds]),
  name: z.string(),
  linkedAt: z.string(),
  viewers: z.array(linkedViewerSchema),
})
export type LinkedAccount = z.infer<typeof linkedAccountSchema>
const linkedAccountsSchema = z.object({ items: z.array(linkedAccountSchema) })
const linkedPeopleSchema = z.object({
  items: z.array(z.object({ id: z.number(), name: z.string(), accounts: z.array(linkedAccountSchema) })),
})
export type LinkedPerson = z.infer<typeof linkedPeopleSchema>["items"][number]
const choiceSchema = z.object({
  username: z.string(),
  serverName: z.string(),
  profiles: z.array(z.object({ id: z.string(), name: z.string() })),
})
export type SiloChoice = z.infer<typeof choiceSchema>

export const linkedAccountsOptions = queryOptions({
  queryKey: ["ui", "accounts"],
  queryFn: async () => linkedAccountsSchema.parse(await (await apiRequest("/api/auth/accounts")).json()).items,
})

export const linkedPeopleOptions = queryOptions({
  queryKey: ["ui", "people", "linked"],
  queryFn: async () => linkedPeopleSchema.parse(await (await apiRequest("/api/people/linked")).json()).items,
})

const base = (purpose: AccountPurpose, kind: AccountKind) =>
  purpose === "sign-in" ? `/auth/sign-in/${kind}` : `/api/auth/accounts/${kind}`

export async function startAccount(purpose: AccountPurpose, kind: AccountKind) {
  const start = startSchema.parse(await (await apiRequest(base(purpose, kind), jsonRequest("POST"))).json())
  const address = new URL(start.authUrl)
  if (
    kind === "plex"
      ? address.protocol !== "https:" || address.hostname !== "app.plex.tv"
      : !/^https?:$/.test(address.protocol)
  )
    throw new Error(`Invalid ${kindNames[kind]} sign-in address`)
  return start
}

/** What one poll found: still waiting, or done with what the server answered. */
export type PollResult =
  | { state: "pending" }
  | { state: "signed-in" }
  | { state: "linked"; accounts: LinkedAccount[] }
  | { state: "choose"; choice: SiloChoice }

export async function pollAccount(purpose: AccountPurpose, kind: AccountKind): Promise<PollResult> {
  const response = await apiRequest(`${base(purpose, kind)}/poll`, jsonRequest("POST"))
  if (response.status === 202) return { state: "pending" }
  if (purpose === "sign-in") return { state: "signed-in" }
  const body: unknown = await response.json()
  if (kind === "silo") return { state: "choose", choice: choiceSchema.parse(body) }
  return { state: "linked", accounts: linkedAccountsSchema.parse(body).items }
}

export async function cancelAccount(purpose: AccountPurpose) {
  await apiRequest(purpose === "sign-in" ? "/auth/sign-in/cancel" : "/api/auth/accounts/cancel", jsonRequest("POST"))
}

export async function chooseSiloProfiles(profiles: string[]) {
  return linkedAccountsSchema.parse(
    await (await apiRequest("/api/auth/accounts/silo", jsonRequest("PUT", { profiles }))).json()
  ).items
}

export async function unlinkAccount(kind: AccountKind) {
  await apiRequest(`/api/auth/accounts/${kind}`, jsonRequest("DELETE"))
}

export type LinkedViewer = LinkedAccount["viewers"][number]

/** Each media server an account covers, once, in order, with the viewers it covers there. */
export function accountServers(account: LinkedAccount) {
  const byServer = new Map<string, { id: string; name: string; recorded: boolean; viewers: LinkedViewer[] }>()
  for (const viewer of account.viewers) {
    const server = byServer.get(viewer.serverId) ?? {
      id: viewer.serverId,
      name: viewer.serverName,
      recorded: viewer.serverRecorded,
      viewers: [],
    }
    server.viewers.push(viewer)
    byServer.set(viewer.serverId, server)
  }
  return [...byServer.values()]
}
