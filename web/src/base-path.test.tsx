import { ownerGroups } from "@/test/groups"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router"
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterAll, afterEach, expect, test, vi } from "vitest"
import { createAppRouter } from "@/router"
import { signInReturnTo } from "@/lib/auth"

const base = vi.hoisted(() => {
  const element = document.createElement("base")
  element.href = "/media/apps/curate/"
  document.head.prepend(element)
  return element
})
afterAll(() => base.remove())
afterEach(() => vi.unstubAllGlobals())

function openApp(path: string, authenticated: boolean) {
  const requests: string[] = []
  vi.stubGlobal("fetch", async (url: string) => {
    requests.push(url)
    switch (url) {
      case "/media/apps/curate/auth/status":
        return Response.json(
          {
            setupRequired: false,
            authenticated,
            groups: authenticated ? ownerGroups({ "radarr/one": "radarr" }) : undefined,
          },
          authenticated ? { headers: { "Curatebrr-Sources": "selected,tmdbApi" } } : undefined
        )
      case "/media/apps/curate/auth/sign-in":
        authenticated = true
        return Response.json({ username: "owner" })
      case "/media/apps/curate/api/auth/me":
        return Response.json({ username: "owner" })
      case "/media/apps/curate/api/mismatches":
        return Response.json({ items: [], lastCompare: null, unanswered: [] })
      case "/media/apps/curate/api/servers":
        return Response.json({ items: [] })
      case "/media/apps/curate/api/streams":
        return Response.json({ items: [], servers: [], count: 0 })
      case "/media/apps/curate/api/requests/moon":
        return Response.json({
          id: "moon",
          ownerId: "owner",
          connectionId: "radarr/one",
          tmdbId: 17431,
          movie: null,
          state: "accepted",
          problem: "",
          qualityProfileId: 4,
          rootFolderPath: "/movies",
          createdAt: "2026-11-16T10:00:00Z",
          updatedAt: "2026-11-16T10:00:00Z",
        })
      default:
        return new Response(null, { status: 503 })
    }
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const history = createMemoryHistory({ initialEntries: [path] })
  const router = createAppRouter(history, client)
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return { history, requests }
}

test("sign-in restores a nested deep link and keeps links, assets and live updates under the same base", async () => {
  const events = vi.fn()
  vi.stubGlobal(
    "EventSource",
    class extends EventTarget {
      constructor(url: string) {
        super()
        events(url)
      }
      close() {}
    }
  )
  const { history, requests } = openApp("/media/apps/curate/mismatches?state=open#arrival", false)
  await screen.findByRole("heading", { name: "Sign in" })
  expect(history.location.pathname).toBe("/media/apps/curate/sign-in")
  fireEvent.change(screen.getByLabelText("Username"), { target: { value: "owner" } })
  fireEvent.change(screen.getByLabelText("Password"), { target: { value: "correct password" } })
  fireEvent.click(screen.getByRole("button", { name: "Sign in" }))
  await screen.findByRole("heading", { name: "Mismatches" })
  expect(history.location.href).toBe("/media/apps/curate/mismatches?state=open#arrival")
  expect(screen.getByRole("link", { name: "Skip to content" }).getAttribute("href")).toBe(
    "/media/apps/curate/mismatches?state=open#content"
  )
  const nav = within(screen.getByRole("navigation", { name: "Primary" }))
  expect(nav.getByRole("link", { name: "Home" }).getAttribute("href")).toBe("/media/apps/curate/")
  expect(screen.getByRole("img", { name: "TMDB" }).getAttribute("src")).toBe("/media/apps/curate/tmdb.svg")
  expect(events).toHaveBeenCalledWith("/media/apps/curate/api/events")
  expect(requests).toContain("/media/apps/curate/api/mismatches")
  expect(requests.every(url => url.startsWith("/media/apps/curate/"))).toBe(true)
})

test("an existing session follows a sign-in return and a legacy request redirect with one prefix", async () => {
  const target = encodeURIComponent("/media/apps/curate/requests?requestId=moon")
  const { history } = openApp(`/media/apps/curate/sign-in?returnTo=${target}`, true)
  await waitFor(() =>
    expect(history.location.href).toBe("/media/apps/curate/movie/17431?connectionId=radarr%2Fone&requestId=moon")
  )
  await screen.findByRole("heading", { name: "Movie · TMDB 17431" })
})

test.each([
  "/media/apps/curate-other/account",
  "/media/apps/curate/../account",
  "/media/apps/curate/%2e%2e/account",
  "/media/apps/curate//example.com",
  "/media/apps/curate/sign-in/",
  "/media/apps/curate/setup?returnTo=/",
])("sign-in falls back to the mounted home for %s", target => {
  expect(signInReturnTo(target)).toBe("/media/apps/curate/")
})
