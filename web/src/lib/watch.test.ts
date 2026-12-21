import { expect, test } from "vitest"
import { positionOf, type Person, viewerChoices, type WatchViewer } from "@/lib/watch"

const viewer = (id: number, name: string, serverKind: "plex" | "silo", personId: number | null = null) => ({
  id,
  name,
  serverKind,
  personId,
})

test("options that read alike name their media servers, then a number", () => {
  const first = [viewer(1, "Soren", "plex", 5), viewer(2, "Soren", "silo", 5)]
  const second = [viewer(3, "soren", "plex", 6), viewer(4, "SOREN", "silo", 6)]
  const people: Person[] = [
    { id: 5, name: "Soren", viewers: first },
    { id: 6, name: "Soren", viewers: second },
  ]
  const viewers: WatchViewer[] = [...first, ...second, viewer(7, "Soren", "plex"), viewer(8, "Soren ", "plex")]
  expect(viewerChoices(viewers, people).map(([, name]) => name)).toEqual([
    "All users",
    "Soren (Plex and Silo)",
    "Soren (Plex and Silo, 2)",
    "Soren (Plex)",
    "Soren (Plex, 2)",
  ])
})

test("when the people read fails every viewer is a choice, and an unread person is named as one", () => {
  const viewers = [viewer(1, "Mara", "plex", 5), viewer(2, "Mara", "silo", 5), viewer(3, "Lu", "silo")]
  expect(viewerChoices(viewers, undefined, "person:5")).toEqual([
    ["", "All users"],
    ["viewer:3", "Lu"],
    ["viewer:1", "Mara (Plex)"],
    ["viewer:2", "Mara (Silo)"],
    ["person:5", "Selected person"],
  ])
})

test("a person alike only to a viewer keeps its name, and the viewer names its media server", () => {
  const soren = [viewer(1, "Soren", "plex", 5), viewer(2, "Soren", "silo", 5)]
  expect(
    viewerChoices([...soren, viewer(3, " SOREN ", "silo")], [{ id: 5, name: "Soren", viewers: soren }]).map(
      ([, name]) => name
    )
  ).toEqual(["All users", "Soren", "SOREN (Silo)"])
})

test("only native observations keep a sub-threshold position below 90%", () => {
  for (const kind of ["jellyfin", "emby"]) {
    expect(positionOf(89.9999999, 100, kind)).toBe("1:29 of 1:40 (89%)")
    expect(positionOf(90, 100, kind)).toBe("1:30 of 1:40 (90%)")
    const duration = 72_000_020_000 / 1e7
    expect(positionOf(64_800_017_999 / 1e7, duration, kind)).toContain("(89%)")
    expect(positionOf(64_800_018_000 / 1e7, duration, kind)).toContain("(90%)")
    expect(positionOf(64_800_018_001 / 1e7, duration, kind)).toContain("(90%)")
  }
  expect(positionOf(89.9, 100, "recorder")).toBe("1:29 of 1:40 (90%)")
})
