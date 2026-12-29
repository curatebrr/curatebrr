import { ownerGroups } from "@/test/groups"
import { GroupContext } from "@/lib/groups"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, expect, test, vi } from "vitest"
import { TautulliImport } from "./tautulli-import"

vi.mock("@tanstack/react-router", () => ({ useRouter: () => ({}), useNavigate: () => vi.fn() }))

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})
test("a completed import offers Run again and starts a new run", async () => {
  const calls: string[] = []
  const state = {
    status: "done",
    error: "",
    rowsRead: 1,
    total: 1,
    imported: 1,
    existing: 0,
    skippedCutoff: 0,
    skippedOverlap: 0,
    skippedMalformed: 0,
    completedTrue: 1,
    completedFalse: 0,
    completedUnknown: 0,
    siloOverlap: 0,
    siloOverlapNote: "",
    cutoff: "",
  }
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      calls.push(`${init?.method || "GET"} ${url}`)
      return new Response(JSON.stringify(init?.method === "POST" ? { accepted: true } : state), {
        headers: { "Content-Type": "application/json" },
      })
    })
  )
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <GroupContext.Provider value={ownerGroups({ source: "tautulli" })}>
      <QueryClientProvider client={client}>
        <TautulliImport id="source" />
      </QueryClientProvider>
    </GroupContext.Provider>
  )
  const again = await screen.findByRole("button", { name: "Run again" })
  expect(again.hasAttribute("disabled")).toBe(false)
  fireEvent.click(again)
  await waitFor(() => expect(calls).toContain("POST /api/watch/tautulli/source"))
})
