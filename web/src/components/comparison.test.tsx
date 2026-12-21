import { fireEvent, render, screen, within } from "@testing-library/react"
import { expect, test } from "vitest"
import { EventBatch } from "@/components/event-batch"
import { FileComparison } from "@/components/mismatches"
import { eventGroups } from "@/lib/event-groups"

test("file differences keep every version and only match equal paths with equal positive sizes", () => {
  const match = { path: "/library/Show.S01E01.mkv", size: 125 }
  const unknown = { path: "/library/Show.S01E02.mkv", size: 0 }
  const upgrade = { path: "/library/Show_S01E03.mkv", size: 901 }
  const samePath = { path: "/library/Show.S01E04.mkv", size: 600 }
  render(
    <FileComparison
      arr="TV"
      server="Plex"
      expected={[match, unknown, upgrade, samePath, { path: "/only/expected.mkv", size: 26 }]}
      actual={[
        { path: "/only/extra.mkv", size: 55 },
        { ...samePath, size: 601 },
        { path: "/library/Show_S01E03_old.mkv", size: 501 },
        unknown,
        { ...match, size: 123 },
        match,
      ]}
    />
  )
  const episode = screen.getByText("S01E03").closest("details")
  if (!episode) throw new Error("Missing episode comparison")
  expect(screen.getByText("Plex is 400 bytes smaller")).toBeTruthy()
  fireEvent.click(screen.getByText("Path and size differ"))
  expect(episode.open).toBe(true)
  expect(episode.querySelector(".file-line p")?.textContent).toBe(upgrade.path)
  expect(episode.querySelector("mark")?.textContent).toBe("_old")
  expect(episode.querySelector("mark")?.parentElement?.textContent).toBe("/library/Show_S01E03_old.mkv")
  for (const bytes of ["901 bytes", "501 bytes"]) {
    expect(within(episode).getByText(bytes, { selector: "summary .file-sizes span" })).toBeTruthy()
    expect(within(episode).getByText(bytes, { selector: ".file-line span" })).toBeTruthy()
  }
  expect(screen.getByText("1 matching file")).toBeTruthy()
  expect(screen.getByText("Size unverified")).toBeTruthy()
  expect(screen.getByText("Size differs")).toBeTruthy()
  expect(screen.getAllByText("Only on Plex")).toHaveLength(2)
  expect(screen.getByText("Only in TV")).toBeTruthy()
  expect(screen.getByText("123 bytes", { selector: "summary .file-sizes span" })).toBeTruthy()
  expect(screen.getByText("123 bytes", { selector: ".file-line span" })).toBeTruthy()
})

test("the comparison shows unequal bytes even when both sizes round to the same GiB", () => {
  const file = { path: "Show.S04E09.mkv", size: 2 ** 31 }
  render(<FileComparison arr="TV" server="Plex" expected={[file]} actual={[{ ...file, size: file.size + 1 }]} />)
  const sizes = screen.getByText("S04E09").closest("summary")?.querySelector(".file-sizes")
  expect(sizes?.textContent).toContain(`${file.size.toLocaleString()} B`)
  expect(sizes?.textContent).toContain(`${(file.size + 1).toLocaleString()} B`)
})

test("different episode numbers remain separate even with just one file on each side", () => {
  render(
    <FileComparison
      arr="TV"
      server="Plex"
      expected={[{ path: "Show_S01E03.mkv", size: 123 }]}
      actual={[{ path: "Show_S01E04.mkv", size: 321 }]}
    />
  )
  expect(screen.getByText("S01E03")).toBeTruthy()
  expect(screen.getByText("S01E04")).toBeTruthy()
  expect(screen.getByText("Only in TV")).toBeTruthy()
  expect(screen.getByText("Only on Plex")).toBeTruthy()
})

test("event summaries only combine adjacent repeats within the minute and retain original times and states", () => {
  const row = { server: "Plex", state: "Sent", detail: "Updated library", occurredAt: "2026-12-19T19:22:59Z" }
  const events = [
    { ...row, id: "4" },
    { ...row, id: "3", state: "Confirmed", occurredAt: "2026-12-19T19:22:01Z" },
    { ...row, id: "2", server: "Silo" },
    { ...row, id: "1" },
    { ...row, id: "0", occurredAt: "2026-12-19T19:21:59Z" },
  ]
  const groups = eventGroups(events)
  expect(groups.map(group => group.events.map(event => event.id))).toEqual([["4", "3"], ["2"], ["1"], ["0"]])
  const { container } = render(<EventBatch events={groups[0].events} />)
  fireEvent.click(screen.getByText("2 events · Sent × 1 · Confirmed × 1"))
  expect(Array.from(container.querySelectorAll<HTMLTimeElement>("details[open] time"), time => time.dateTime)).toEqual([
    events[0].occurredAt,
    events[1].occurredAt,
  ])
})
