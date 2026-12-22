import { groupSchema, groupSequence } from "@/lib/groups"
import { fetchWithSources } from "@/lib/outside-sources"
import { queryOptions } from "@tanstack/react-query"
import { z } from "zod"
import { appBase, appPath } from "@/lib/app-path"

const statusSchema = z.object({
  groups: groupSchema.optional(),
  setupRequired: z.boolean(),
  authenticated: z.boolean(),
  requester: z.object({ username: z.string(), movies: z.boolean(), tv: z.boolean() }).optional(),
})
const ownerSchema = z.object({ username: z.string(), apiKeySet: z.boolean().optional() })
const apiKeySchema = z.object({ key: z.string() })

export function signInReturnTo(value: unknown) {
  if (typeof value !== "string" || !value.startsWith(appBase) || value.startsWith("//") || value.includes("\\"))
    return appBase
  const base = "http://curatebrr.invalid"
  try {
    const target = new URL(value, base)
    if (target.origin !== base || !target.pathname.startsWith(appBase)) return appBase
    const route = decodeURIComponent(target.pathname.slice(appBase.length))
    if (/^[/\\]|^(setup|sign-in)\/*$/i.test(route)) return appBase
    return target.pathname + target.search + target.hash
  } catch {
    return appBase
  }
}

export const credentialsSchema = z.object({
  username: z.string().trim().min(1, "Enter a username."),
  password: z.string().min(1, "Enter a password."),
})

export class AuthRequestError extends Error {
  readonly status: number

  constructor(status: number, message = "Sign-in request failed") {
    super(message)
    this.status = status
  }
}

export function isUnauthorized(error: unknown) {
  return error instanceof AuthRequestError && error.status === 401
}

async function request(path: string, init?: RequestInit, failureMessage?: string) {
  const response = await fetchWithSources(appPath(path), { credentials: "same-origin", cache: "no-store", ...init })
  if (!response.ok) throw new AuthRequestError(response.status, failureMessage)
  return response
}

export const authStatusOptions = queryOptions({
  queryKey: ["auth", "status"],
  queryFn: async () => {
    // Several route loads can share one request, including loads after a groups refresh.
    const started = groupSequence()
    const status = statusSchema.parse(await (await request("/auth/status")).json())
    return { ...status, groupSequence: started }
  },
  staleTime: 0,
  retry: false,
})

export const ownerOptions = queryOptions({
  queryKey: ["auth", "owner"],
  queryFn: async () => ownerSchema.parse(await (await request("/api/auth/me")).json()),
  retry: false,
})

export async function submitCredentials(mode: "setup" | "sign-in", credentials: z.infer<typeof credentialsSchema>) {
  await request(`/auth/${mode}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(credentials),
  })
}

export async function signOut() {
  await request("/api/auth/sign-out", { method: "POST" }, "Sign-out failed. Try again.")
  announceSessionChange()
}

// The result belongs only to the transient key dialog, outside Query caches.
export async function generateAPIKey() {
  return apiKeySchema.parse(await (await request("/api/auth/api-key", { method: "POST" })).json()).key
}

export type RequesterSession = NonNullable<z.infer<typeof statusSchema>["requester"]>

let sessionChannel: BroadcastChannel | undefined

const sessionChanges = new EventTarget()

export function onSessionChange(release: () => void) {
  sessionChanges.addEventListener("change", release)
  return () => sessionChanges.removeEventListener("change", release)
}

export function announceSessionChange() {
  sessionChanges.dispatchEvent(new Event("change"))
  sessionChannel?.postMessage("changed")
}

export function watchSessionChanges(reset: () => void) {
  const changed = () => {
    sessionChanges.dispatchEvent(new Event("change"))
    reset()
  }
  if (window.BroadcastChannel) {
    sessionChannel = new BroadcastChannel(`curatebrr-session-${appBase}`)
    sessionChannel.onmessage = changed
  }
  const restore = (event: PageTransitionEvent) => {
    if (event.persisted) changed()
  }
  window.addEventListener("pageshow", restore)
  return () => {
    window.removeEventListener("pageshow", restore)
    sessionChannel?.close()
    sessionChannel = undefined
  }
}
