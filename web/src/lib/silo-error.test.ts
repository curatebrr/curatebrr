import { afterEach, expect, test, vi } from "vitest"
import { apiRequest } from "@/lib/ui-api"

afterEach(() => vi.unstubAllGlobals())

test("connection errors display the backend's sanitized Silo problem", async () => {
  const message = "GET /api/v2/libraries: 404 Profile not found"
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async () =>
        new Response(JSON.stringify({ code: "silo_request_failed", error: message }), {
          status: 502,
          headers: { "Content-Type": "application/json" },
        })
    )
  )
  await expect(apiRequest("/api/connections/libraries")).rejects.toThrow(message)
})

test.each([
  [502, JSON.stringify({ code: "unknown", error: "upstream-private-value" }), "application/json"],
  [502, '{"code":"jellyfin_access_denied","error":"upstream-private-value"', "application/json"],
  [502, JSON.stringify({ error: "upstream-private-value" }), "application/json"],
  [502, "upstream-private-value", "text/plain"],
  [500, JSON.stringify({ code: "silo_request_failed", error: "upstream-private-value" }), "application/json"],
])("unmarked or unexpected server failure %i keeps the recovery message", async (status, body, contentType) => {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(body, { status, headers: { "Content-Type": contentType } }))
  )
  await expect(apiRequest("/api/connections/libraries")).rejects.toThrow(
    "Request failed. Check the connection and try again."
  )
})

test.each([
  ["jellyfin_access_denied", "Jellyfin denied access. Check the user’s permissions or replace the access token."],
  ["emby_access_denied", "Emby denied access. Check library permissions or replace the connection credential."],
])("%s shows fixed recovery advice without upstream text", async (code, advice) => {
  const response = Response.json({ code, error: "private-upstream-value" }, { status: 502 })
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => response)
  )
  await expect(apiRequest("/api/connections/libraries")).rejects.toThrow(advice)
})
