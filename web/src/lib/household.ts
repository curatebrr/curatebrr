import { applySources, fetchWithSources } from "@/lib/outside-sources"
import { queryOptions } from "@tanstack/react-query"
import { z } from "zod"
import { appPath } from "@/lib/app-path"
import { AuthRequestError } from "@/lib/auth-error"
import { jsonRequest } from "@/lib/ui-api"

const kind = z.enum(["movie", "tv"])
const seasons = z.array(z.int().nonnegative()).optional()
const title = z.object({
  kind,
  titleId: z.int().positive(),
  title: z.string(),
  year: z.int().optional(),
  seasons,
  pastRequests: z.array(z.string()).optional(),
  poster: z.url({ protocol: /^https$/, hostname: /^image\.tmdb\.org$/ }).optional(),
})
const entry = z.object({
  titleId: z.int().positive(),
  id: z.string(),
  kind,
  title: z.string(),
  status: z.enum(["pending", "approved", "declined", "available"]),
  seasons,
  allSeasons: z.boolean().optional(),
})
const submission = z.object({
  submissionId: z.string().min(1),
  kind,
  titleId: z.int().positive(),
  seasons,
  allSeasons: z.boolean().optional(),
})

export type HouseholdKind = z.infer<typeof kind>
export type HouseholdTitle = z.infer<typeof title>
export type HouseholdRequest = z.infer<typeof entry>
export type HouseholdSubmission = z.infer<typeof submission>

async function household(path: string, init?: RequestInit) {
  const response = await fetchWithSources(appPath(`/api/household/${path}`), {
    credentials: "same-origin",
    cache: "no-store",
    ...init,
  })
  if (response.status === 401) throw new AuthRequestError(401)
  if (response.status === 403) throw new AuthRequestError(403, "Your access changed. Check your permissions.")
  if (!response.ok) throw new Error("Could not confirm your request. Check My requests or contact the owner.")
  return response
}

const screens = z.object({
  paused: z.boolean(),
  discover: z.boolean(),
  movies: z.boolean(),
  tv: z.boolean(),
  downloads: z.boolean(),
})
export type HouseholdScreens = z.infer<typeof screens>
export async function householdScreens(signal: AbortSignal) {
  const response = await household("screens", { signal })
  const data = screens.parse(await response.json())
  const sources = response.headers.get("Curatebrr-Sources") ?? ""
  if (!signal.aborted) applySources(sources)
  return { ...data, sources }
}

const privateReads = { retry: false, refetchOnWindowFocus: false, refetchOnReconnect: false }

export function householdCatalog(username: string, kind: HouseholdKind, term?: string) {
  return queryOptions({
    queryKey: ["household", username, "catalog", kind, term],
    enabled: term === undefined || !!term.trim(),
    ...privateReads,
    queryFn: async ({ signal }) => {
      const path = term === undefined ? `discover?kind=${kind}` : `search?${new URLSearchParams({ kind, term })}`
      const response = await household(path, { signal })
      return z.array(title).parse(await response.json())
    },
  })
}

export function householdTitle(username: string, kind: HouseholdKind, titleId: number) {
  return queryOptions({
    queryKey: ["household", username, "title", kind, titleId],
    ...privateReads,
    queryFn: async ({ signal }) => {
      const response = await household(`title?kind=${kind}&titleId=${titleId}`, { signal })
      return title.parse(await response.json())
    },
  })
}

export function householdHistory(username: string) {
  return queryOptions({
    queryKey: ["household", username, "requests"],
    ...privateReads,
    queryFn: async ({ signal }) => {
      const response = await household("requests", { signal })
      return z.array(entry).parse(await response.json())
    },
  })
}

export async function requestTitle(input: HouseholdSubmission) {
  const response = await household("requests", jsonRequest("POST", submission.parse(input)))
  return z.tuple([entry]).parse(await response.json())[0]
}

export async function signOutRequester() {
  await household("sign-out", { method: "POST" })
}
