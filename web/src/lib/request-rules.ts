import { queryOptions } from "@tanstack/react-query"
import { z } from "zod"
import { requestJSON, requestTagSchema, requestTarget, type RequestOptions } from "@/lib/requests"
import { apiRequest, jsonRequest } from "@/lib/ui-api"

const ruleSchema = z.object({
  name: z.string(),
  kind: z.enum(["movie", "tv", "music"]),
  choice: z.string().optional(),
  originalLanguage: z.string(),
  anime: z.boolean().optional(),
  connectionId: z.string(),
  arrGeneration: z.number().optional(),
  tags: z.array(requestTagSchema).optional(),
  qualityProfileId: z.number(),
  rootFolderPath: z.string(),
})
const savedRules = z.array(ruleSchema.extend({ arrGeneration: z.number(), destinationChanged: z.boolean().optional() }))
export type RequestRule = z.infer<typeof ruleSchema>
export type SavedRule = z.infer<typeof savedRules>[number]

const path = "/api/requests/rules"
export const requestRules = queryOptions({
  queryKey: ["requests", "rules"],
  queryFn: async () => {
    const response = await apiRequest(path)
    const revision = response.headers.get("Request-Rules-Revision")
    if (!revision) throw new Error("Could not read the request rules revision.")
    return { rules: savedRules.parse(await response.json()), revision }
  },
})

export async function saveRules({ rules, revision }: { rules: RequestRule[]; revision: string }) {
  const body = z.array(ruleSchema).parse(rules)
  const init = jsonRequest("PUT", body)
  await requestJSON(path, { ...init, headers: { ...init.headers, "Request-Rules-Revision": revision } })
}

export function unavailableSettings(rule: RequestRule, options: RequestOptions) {
  const targets = [requestTarget(options.defaults, rule.anime ? "anime" : undefined)]
  if (rule.kind === "tv" && rule.anime === undefined) targets.push(requestTarget(options.defaults, "anime"))
  const missing = []
  for (const target of targets) {
    const profile = rule.qualityProfileId || target.qualityProfileId
    const folder = rule.rootFolderPath || target.rootFolderPath
    if (profile && !options.qualityProfiles.some(item => item.id === profile)) missing.push(`profile ${profile}`)
    if (folder && !options.rootFolders.some(item => item.path === folder)) missing.push(`folder ${folder}`)
  }
  return [...new Set(missing)]
}
