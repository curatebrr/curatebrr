import { fireEvent, render, screen, within } from "@testing-library/react"
import type { ReactElement } from "react"
import { expect, test, vi } from "vitest"
import type { TitleRef } from "@/components/title-link"
import { WatchedView } from "@/components/watched"
import { GroupContext } from "@/lib/groups"
import type { TitlePlay, TitleWatch } from "@/lib/titles"
import { applySources } from "@/lib/outside-sources"
import { ownerGroups } from "@/test/groups"

function renderWatched(view: ReactElement) {
  applySources("selected,library")
  return render(<GroupContext.Provider value={ownerGroups()}>{view}</GroupContext.Provider>)
}

const play = (overrides: Partial<TitlePlay> = {}): TitlePlay => ({
  viewerName: "Theo",
  title: null,
  seasonNumber: null,
  episodeNumber: null,
  startedAt: "2026-12-03T17:30:00Z",
  endedAt: "2026-12-03T18:41:00Z",
  plays: 1,
  completed: null,
  positionSeconds: null,
  durationSeconds: null,
  source: "recorder",
  ...overrides,
})
let viewerIds = 0
const viewer = (
  name: string,
  latest: TitlePlay,
  extra: Partial<TitleWatch["viewers"][number]> = {}
): TitleWatch["viewers"][number] => ({
  key: `viewer:${++viewerIds}`,
  name,
  servers: [{ kind: "silo", name: "Silo" }],
  plays: 1,
  completed: null,
  units: null,
  latest,
  ...extra,
})
const movie: TitleRef = { kind: "movie", tmdbId: 693134 }
const series: TitleRef = { kind: "series", tvdbId: 371980 }
const artist: TitleRef = { kind: "artist", foreignArtistId: "a74b1b7f-71a5-4011-9441-d0b5e4122711" }

function rows() {
  return screen
    .getAllByRole("row")
    .slice(1)
    .map(row => row.textContent)
}

test("a movie shows Completed, a stopped position and the History link", () => {
  const stopped = play({ completed: false, positionSeconds: 3760, durationSeconds: 9960 })
  renderWatched(
    <WatchedView
      title={movie}
      watch={{
        plays: 2,
        shortPlays: 0,
        lastPlayedAt: stopped.endedAt,
        viewers: [
          viewer("Theo", stopped, { completed: false }),
          viewer("Mara", play({ completed: true }), {
            key: "person:1",
            completed: true,
            servers: [
              { kind: "plex", name: null },
              { kind: "silo", name: "Silo" },
            ],
          }),
        ],
        units: [stopped],
      }}
    />
  )
  expect(rows()[0]).toContain("Stopped at 38%")
  expect(rows()[1]).toContain("PlexSilo")
  expect(rows()[0]).toContain("1:02:40 of 2:46:00")
  expect(within(screen.getAllByRole("row")[2]).getByText("Completed")).toBeTruthy()
  expect(screen.getByText("Plays by date")).toBeTruthy()
  expect(screen.getByRole("link", { name: "All plays in History" }).getAttribute("href")).toBe(
    "/watching?title=movie%3A693134"
  )
})

test("a series shows N of M episodes with the episode the viewer is on", () => {
  renderWatched(
    <WatchedView
      title={series}
      total={19}
      watch={{
        plays: 57,
        shortPlays: 0,
        lastPlayedAt: "2026-12-03T18:41:00Z",
        viewers: [
          viewer("Mara", play({ seasonNumber: 2, episodeNumber: 7, completed: false }), {
            plays: 50,
            units: 16,
            completed: true,
          }),
          viewer(
            "Lu",
            play({ seasonNumber: 1, episodeNumber: 1, completed: false, positionSeconds: 360, durationSeconds: 3000 }),
            {
              units: 0,
              completed: false,
            }
          ),
        ],
        units: [play({ seasonNumber: 2, episodeNumber: 7, title: "Chikhai Bardo" })],
      }}
    />
  )
  expect(rows()[0]).toContain("16 of 19 episodes")
  expect(rows()[0]).toContain("On S2 · E7")
  expect(rows()[1]).toContain("0 of 19 episodes")
  expect(rows()[1]).toContain("Stopped S1 · E1 at 12%")
  expect(screen.getByText("S2 · E7 · Chikhai Bardo")).toBeTruthy()
})

test("an artist counts tracks played and groups track plays by album, Album unknown last", () => {
  renderWatched(
    <WatchedView
      title={{ ...artist, artistName: "Radiohead" }}
      total={104}
      watch={{
        plays: 248,
        shortPlays: 0,
        lastPlayedAt: "2026-12-03T18:41:00Z",
        viewers: [
          viewer("Soren", play({ title: "Reckoner" }), {
            servers: [{ kind: "plex", name: "Plex" }],
            plays: 248,
            units: 38,
          }),
        ],
        units: [
          play({ title: "Daydreaming", plays: 11 }),
          play({ title: "Reckoner", plays: 33, album: "In Rainbows" }),
          play({ title: "Everything In Its Right Place", plays: 24, album: "Kid A" }),
          play({ title: "Weird Fishes/Arpeggi", plays: 41, album: "In Rainbows" }),
        ],
      }}
    />
  )
  expect(screen.getByRole("heading", { level: 2, name: "Played" })).toBeTruthy()
  expect(rows()[0]).toContain("38 of 104 tracks")
  expect(rows()[0]).toContain("248 track plays")
  expect(screen.getByText("Plays by album")).toBeTruthy()
  const albums = screen.getAllByRole("heading", { level: 3 })
  expect(albums.map(album => album.textContent)).toEqual(["In Rainbows", "Kid A", "Album unknown"])
  expect(albums[0].querySelector("img")?.getAttribute("src")).toBe(
    "/api/music-art/album/unknown?name=In+Rainbows&artistId=a74b1b7f-71a5-4011-9441-d0b5e4122711&artist=Radiohead&sources=selected%2Clibrary"
  )
  expect(albums[2].querySelector("img")).toBeNull()
  const tracks = (album: string) =>
    within(screen.getByRole("heading", { level: 3, name: album }).parentElement as HTMLElement)
      .getAllByRole("listitem")
      .map(track => track.textContent)
  expect(tracks("In Rainbows")).toEqual([
    expect.stringMatching(/^Reckoner.*33 plays$/),
    expect.stringMatching(/^Weird Fishes\/Arpeggi.*41 plays$/),
  ])
  expect(tracks("Album unknown")).toEqual([expect.stringMatching(/^Daydreaming.*11 plays$/)])
})

test.each([
  { name: "no plays yet keeps the block with its empty state", shortPlays: 0, empty: "No plays yet.", link: false },
  {
    name: "only short plays say they are hidden and keep the History link",
    shortPlays: 2,
    empty: "2 short video plays are hidden.",
    link: true,
  },
])("$name", ({ shortPlays, empty, link }) => {
  renderWatched(
    <WatchedView
      title={series}
      total={19}
      watch={{ plays: 0, shortPlays, lastPlayedAt: null, viewers: [], units: [] }}
    />
  )
  expect(screen.getByRole("heading", { name: "Watched" })).toBeTruthy()
  expect(screen.getByText(empty)).toBeTruthy()
  expect(screen.getByText("Never")).toBeTruthy()
  expect(screen.queryByRole("table")).toBeNull()
  expect(screen.queryByRole("link", { name: "All plays in History" }) !== null).toBe(link)
})

test("unknown totals and progress print the unknown copy, never 0", () => {
  const { unmount } = renderWatched(
    <WatchedView
      title={movie}
      watch={{
        plays: 1,
        shortPlays: 0,
        lastPlayedAt: "2024-03-14T23:52:00Z",
        viewers: [viewer("Soren", play({ source: "tautulli" }))],
        units: [],
      }}
    />
  )
  expect(rows()[0]).toContain("Progress unknown")
  expect(rows()[0]).toContain("Duration unknown")
  expect(rows()[0]).toContain("Tautulli import")
  unmount()
  renderWatched(
    <WatchedView
      title={series}
      watch={{
        plays: 5,
        shortPlays: 0,
        lastPlayedAt: "2026-10-12T20:00:00Z",
        viewers: [
          viewer("Theo", play(), { plays: 5, units: 5, completed: true }),
          viewer("Lu", play(), { plays: 1, units: null }),
        ],
        units: [],
      }}
    />
  )
  expect(rows()[0]).toContain("5 episodes watched")
  expect(rows()[0]).toContain("Episode total unknown")
  expect(rows()[1]).toContain("Progress unknown")
  expect(rows().join(" ")).not.toMatch(/\b0 of\b/)
})

test("a failed read says so and retries", () => {
  const retry = vi.fn()
  renderWatched(<WatchedView title={artist} failed="Lidarr did not return the artist" onRetry={retry} />)
  expect(screen.getByRole("alert").textContent).toContain("Plays did not load. Lidarr did not return the artist.")
  fireEvent.click(screen.getByRole("button", { name: "Retry" }))
  expect(retry).toHaveBeenCalledOnce()
})
