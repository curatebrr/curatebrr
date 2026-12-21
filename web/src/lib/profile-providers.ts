import { queryOptions } from "@tanstack/react-query"
import { z } from "zod"
import { apiRequest, jsonRequest } from "@/lib/ui-api"

const path = "/api/auth/profile-providers"
const provider = z.object({ connectionId: z.string(), label: z.string(), allowHTTP: z.boolean() })
export type ProfileProvider = z.infer<typeof provider>

export const profileProviderOptions = queryOptions({
  queryKey: ["ui", "admin-profile-providers"],
  queryFn: async () => z.object({ items: z.array(provider) }).parse(await (await apiRequest(path)).json()).items,
})

export function saveProfileProvider(id: string, settings: Omit<ProfileProvider, "connectionId"> | null) {
  return apiRequest(
    `${path}/${encodeURIComponent(id)}`,
    settings ? jsonRequest("PUT", settings) : jsonRequest("DELETE")
  )
}
