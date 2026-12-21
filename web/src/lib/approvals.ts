import { queryOptions } from "@tanstack/react-query"
import { z } from "zod"
import { requestJSON, requestTagSchema } from "@/lib/requests"
import { jsonRequest } from "@/lib/ui-api"
import type { HouseholdKind } from "@/lib/household"

const permissions = z.object({
  enabled: z.boolean(),
  movies: z.boolean(),
  tv: z.boolean(),
  autoMovies: z.boolean(),
  autoTV: z.boolean(),
})
const requester = permissions.extend({ id: z.string(), username: z.string() })
const source = z.object({ connectionId: z.string(), arrGeneration: z.int().nonnegative() })
const sources = z.object({ movie: source.optional(), tv: source.optional() })
const target = z.object({
  qualityProfileId: z.int(),
  rootFolderPath: z.string(),
  tags: z.array(requestTagSchema).optional(),
})
const edits = target.extend({
  overrideConnectionId: z.string(),
  tagConnectionId: z.string(),
  tagGeneration: z.int().nonnegative().optional(),
})
const approval = z.object({
  id: z.string(),
  requesterId: z.string(),
  kind: z.enum(["movie", "tv"]),
  title: z.string(),
  seasons: z.array(z.int()).optional(),
  allSeasons: z.boolean(),
  choice: z.string().optional(),
  edits,
  destination: target.extend({
    connectionId: z.string(),
    generation: z.int().nonnegative(),
    reason: z.string(),
    managed: z.boolean(),
    needsReview: z.boolean(),
    minimumAvailability: z.string().optional(),
  }),
  state: z.enum(["pending", "approving", "reconfirm", "approved", "declined", "superseded"]),
  revision: z.int().positive(),
  reason: z.string(),
  automatic: z.boolean(),
})

export type RequestPermissions = z.infer<typeof permissions>
export type Requester = z.infer<typeof requester>
export type HouseholdSource = z.infer<typeof source>
export type Approval = z.infer<typeof approval>
export type ApprovalEdits = z.infer<typeof edits>

const accountsPath = "/api/auth/requesters"
const sourcesPath = "/api/requests/sources"
const approvalsPath = "/api/requests/approvals"

export const requesters = queryOptions({
  queryKey: ["requests", "requesters"],
  queryFn: async () => z.array(requester).parse(await requestJSON(accountsPath)),
})
export const householdSources = queryOptions({
  queryKey: ["requests", "sources"],
  queryFn: async () => sources.parse(await requestJSON(sourcesPath)),
})
export const approvalQueue = queryOptions({
  queryKey: ["requests", "approvals"],
  queryFn: async () => z.array(approval).parse(await requestJSON(approvalsPath)),
})

export async function createRequester(username: string, password: string, grants: RequestPermissions) {
  const body = { username, password, ...permissions.parse(grants) }
  return requester.parse(await requestJSON(accountsPath, jsonRequest("POST", body), "Could not create this account."))
}

export async function updateRequester(id: string, grants: RequestPermissions) {
  const path = `${accountsPath}/${encodeURIComponent(id)}`
  return requester.parse(
    await requestJSON(path, jsonRequest("PUT", permissions.parse(grants)), "Could not update this account.")
  )
}

export async function saveHouseholdSource(kind: HouseholdKind, selection: HouseholdSource) {
  return sources.parse(await requestJSON(`${sourcesPath}/${kind}`, jsonRequest("PUT", source.parse(selection))))
}

type Decision = { action: "review"; edits: ApprovalEdits } | { action: "approve" | "decline"; reason: string }

export async function decideRequest({ id, revision }: Approval, decision: Decision) {
  const path = `${approvalsPath}/${encodeURIComponent(id)}/${decision.action}`
  const body =
    decision.action === "review"
      ? { revision, edits: edits.parse(decision.edits) }
      : { revision, reason: decision.reason }
  return approval.parse(await requestJSON(path, jsonRequest("POST", body)))
}
