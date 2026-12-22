import { render, screen, cleanup } from "@testing-library/react"
import type { ReactNode } from "react"
import { afterEach, expect, test, vi } from "vitest"
import { Progress, SavedRequestCard } from "@/components/catalog"
import { RequestWatchProgress } from "@/components/request-watch"
import { GroupContext } from "@/lib/groups"
import type { RequestRecord } from "@/lib/requests"
import { ownerGroups } from "@/test/groups"

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, "aria-label": label }: { children: ReactNode; "aria-label"?: string }) => (
    <a href="/" aria-label={label}>
      {children}
    </a>
  ),
}))

afterEach(cleanup)
const common = {
  id: "request",
  ownerId: "owner",
  connectionId: "arr",
  state: "accepted",
  problem: "",
  qualityProfileId: 1,
  rootFolderPath: "/movies",
  createdAt: "2026-12-01T00:00:00Z",
  updatedAt: "2026-12-01T00:00:00Z",
  progressStatus: "confirmed",
  confirmedBy: "Plex Video",
  watch: { watched: 1, total: 1, viewers: 2, viewerName: "Alex", endedAt: "2026-12-04T13:00:00Z" },
} as const
const movie: RequestRecord = { ...common, kind: "movie", tmdbId: 1, movie: null }

test("Watched keeps acquisition evidence and shows the latest viewer, count and play time", () => {
  render(
    <GroupContext.Provider value={ownerGroups({ arr: "radarr" })}>
      <SavedRequestCard record={movie} />
    </GroupContext.Provider>
  )
  expect(screen.getByRole("img", { name: "Confirmed on Plex Video, Watched, step 6 of 6" })).toBeTruthy()
  expect(screen.getAllByText("Confirmed on Plex Video")).not.toHaveLength(0)
  expect(screen.getByText("Watched")).toBeTruthy()
  expect(screen.getByText(/Alex · 2 users/)).toBeTruthy()
  expect(screen.getByText(new Date("2026-12-04T13:00:00Z").toLocaleString())).toBeTruthy()
})

test("series shows partial requested episodes and then Watched", () => {
  const series: RequestRecord = {
    ...common,
    kind: "tv",
    tvdbId: 1,
    series: null,
    allSeasons: false,
    seasons: [1],
    progress: { total: 2, current: 2, downloading: 0 },
    watch: { ...common.watch, watched: 1, total: 2 },
  }
  const { rerender } = render(<RequestWatchProgress record={series} />)
  expect(screen.getByText("1 of 2 episodes watched")).toBeTruthy()
  rerender(<RequestWatchProgress record={{ ...series, watch: { ...common.watch, watched: 2, total: 2 } }} />)
  expect(screen.getByText("Watched")).toBeTruthy()
})

test("missing completion evidence adds nothing", () => {
  const { container } = render(<RequestWatchProgress record={{ ...movie, watch: undefined }} />)
  expect(container.childElementCount).toBe(0)
})

test("music requests keep their existing display", () => {
  const music: RequestRecord = { ...common, kind: "artist", artistMbid: "artist", artist: null }
  const { container } = render(<RequestWatchProgress record={music} />)
  expect(container.childElementCount).toBe(0)
})

test.each([
  [4, "Confirmed on Silo", ["done", "done", "done", "done", "done", "current"]],
  [3, "Imported", ["done", "done", "done", "done", "", "current"]],
])("Watched retains every reached acquisition mark at stage %s", (stage, status, expected) => {
  const { container } = render(<Progress stage={stage} status={status} trackWatch watchStatus="Watched" />)
  expect(Array.from(container.querySelectorAll(".request-progress-steps i"), mark => mark.className)).toEqual(expected)
  expect(screen.getByText(status)).toBeTruthy()
})

test("series with an unknown episode total keeps its completed plays without claiming Watched", () => {
  const series: RequestRecord = {
    ...common,
    kind: "tv",
    tvdbId: 1,
    series: null,
    allSeasons: false,
    seasons: [1],
    progress: { total: 0, current: 0, downloading: 0 },
    watch: { watched: 3, viewers: 1, viewerName: "Alex", endedAt: common.watch.endedAt },
  }
  render(<RequestWatchProgress record={series} />)
  expect(screen.getByText("3 episodes watched")).toBeTruthy()
  expect(screen.queryByText("Watched", { exact: true })).toBeNull()
})

test("series at or above its known total reads Watched", () => {
  const series: RequestRecord = {
    ...common,
    kind: "tv",
    tvdbId: 1,
    series: null,
    allSeasons: false,
    seasons: [1],
    progress: { total: 2, current: 2, downloading: 0 },
    watch: { ...common.watch, watched: 3, total: 2 },
  }
  render(<RequestWatchProgress record={series} />)
  expect(screen.getByText("Watched", { exact: true })).toBeTruthy()
  expect(screen.queryByText("3 of 2 episodes watched")).toBeNull()
})
