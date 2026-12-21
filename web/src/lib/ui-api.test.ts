import { afterEach, expect, test, vi } from "vitest"
import { apiRequest } from "@/lib/ui-api"

afterEach(() => vi.unstubAllGlobals())

test.each([
  [
    409,
    JSON.stringify({ error: "Mismatch changed. Reload before refreshing." }),
    "application/json",
    "Mismatch changed. Reload before refreshing.",
  ],
  [400, JSON.stringify({ message: "Choose a managed library." }), "application/json", "Choose a managed library."],
  [422, "The selected library no longer exists.", "text/plain", "The selected library no longer exists."],
])("client error %i preserves the server's message", async (status, body, contentType, message) => {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(body, { status, headers: { "Content-Type": contentType } }))
  )
  await expect(apiRequest("/api/mismatches/one/refresh")).rejects.toMatchObject({ message, status })
})

test("network failures retain the connection recovery message", async () => {
  vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new TypeError("Failed to fetch")))
  await expect(apiRequest("/api/mismatches")).rejects.toThrow("Request failed. Check the connection and try again.")
})
