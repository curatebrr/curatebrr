import { queryOptions } from "@tanstack/react-query"
import { z } from "zod"
import { profileKinds, type AccountPurpose, type ProfileKind } from "@/lib/accounts"
import { apiRequest, jsonRequest } from "@/lib/ui-api"

const provider = z.object({
  id: z.string().min(1),
  kind: z.enum(profileKinds),
  label: z.string().min(1),
  insecure: z.boolean(),
})
export type Provider = z.infer<typeof provider>

const link = z.object({
  id: z.number().int().positive(),
  kind: z.enum(profileKinds),
  label: z.string(),
  name: z.string(),
  providers: z.array(z.string()),
})
export type ProfileLink = z.infer<typeof link>

const challenge = z.object({
  attempt: z.string().min(1),
  code: z.string().min(1),
  expiresAt: z.iso.datetime({ offset: true }),
  interval: z.number().int().positive(),
  approveUrl: z.url({ protocol: /^https?$/ }).optional(),
})
export type Challenge = z.infer<typeof challenge>

export const publicProviders = queryOptions({
  queryKey: ["ui", "profile-providers"],
  queryFn: async () =>
    z
      .object({ items: z.array(provider) })
      .parse(
        await (
          await apiRequest(
            "/auth/profile-providers",
            browserHTTP() ? { headers: { "X-Curatebrr-Browser-HTTP": "true" } } : undefined
          )
        ).json()
      ).items,
  retry: false,
})

export const myProfiles = (username: string) =>
  queryOptions({
    queryKey: ["ui", "profiles", username],
    queryFn: async ({ signal }) =>
      z.object({ items: z.array(link) }).parse(await (await apiRequest("/auth/profiles", { signal })).json()).items,
    retry: false,
    gcTime: 0,
  })

const base = (purpose: AccountPurpose) => (purpose === "link" ? "/auth/profiles" : "/auth/sign-in")
export const browserHTTP = () => window.location.protocol === "http:"

// Proofs bypass the query and mutation caches. Never follow a redirect with credentials.
function post(path: string, data: unknown, signal: AbortSignal) {
  return apiRequest(path, { ...jsonRequest("POST", data), signal, redirect: "error" })
}

function startBody(provider: string) {
  return browserHTTP() ? { provider, browserHTTP: true } : { provider }
}

async function verifySuccess(purpose: AccountPurpose, reply: Response) {
  if (purpose === "link" && reply.status === 204) return
  if (purpose === "sign-in" && reply.status === 200) {
    z.object({ username: z.string().min(1) }).parse(await reply.json())
    return
  }
  throw new Error("Unexpected profile response")
}

export type QuickConnectKind = Exclude<ProfileKind, "emby">

export async function startQuickConnect(
  purpose: AccountPurpose,
  kind: QuickConnectKind,
  provider: string,
  signal: AbortSignal
) {
  const reply = await post(`${base(purpose)}/${kind}`, startBody(provider), signal)
  if (reply.status !== 201) throw new Error("Quick Connect unavailable")
  const started = challenge.parse(await reply.json())
  if (kind === "silo" && !started.approveUrl) throw new Error("Silo approval address missing")
  return started
}

export async function pollQuickConnect(
  purpose: AccountPurpose,
  kind: QuickConnectKind,
  attempt: string,
  signal: AbortSignal
) {
  const reply = await post(`${base(purpose)}/${kind}/poll`, { attempt }, signal)
  if (reply.status === 202) {
    z.object({ pending: z.literal(true) }).parse(await reply.json())
    return false
  }
  await verifySuccess(purpose, reply)
  return true
}

export async function verifyEmby(
  purpose: AccountPurpose,
  provider: string,
  credentials: { username: string; password: string },
  signal: AbortSignal
) {
  const reply = await post(`${base(purpose)}/emby`, { ...startBody(provider), ...credentials }, signal)
  await verifySuccess(purpose, reply)
}

export function cancelProfile(purpose: AccountPurpose) {
  return apiRequest(`${base(purpose)}/cancel`, { ...jsonRequest("POST"), keepalive: true, redirect: "error" })
}

export function unlinkProfile(id: number) {
  return apiRequest(`/auth/profiles/${id}`, { ...jsonRequest("DELETE"), redirect: "error" })
}
