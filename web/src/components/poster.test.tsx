import { act, fireEvent, render, screen } from "@testing-library/react"
import { expect, test, vi } from "vitest"
import { Poster } from "@/components/poster"
import { TMDBAttribution } from "@/components/tmdb-attribution"
import { applySources, fetchWithSources } from "@/lib/outside-sources"
import { requestJSON } from "@/lib/requests"

function update(sources: string) {
  act(() => applySources(sources))
}

test("mounted posters and their fallbacks follow the latest permissions", () => {
  const title = "Snow"
  const posterUrl = "https://image.tmdb.org/t/p/w342/snow.jpg"
  const musicUrl = "/api/music-art/album/unknown?name=Snow"
  render(
    <>
      <Poster data={{ title, posterUrl }} musicUrl={musicUrl} />
      <TMDBAttribution />
    </>
  )
  const poster = () => screen.queryByRole("img", { name: "Snow poster" })
  expect(poster()).toBeNull()
  update("selected,coverArtArchive,remotePosters")
  const cached = poster()?.getAttribute("src")
  expect(cached).toBe(`${musicUrl}&sources=selected%2CcoverArtArchive%2CremotePosters`)
  update("selected,remotePosters")
  expect(poster()?.getAttribute("src")).not.toBe(cached)
  fireEvent.error(screen.getByRole("img", { name: "Snow poster" }))
  expect(poster()).toBeNull()
  expect(screen.getByText(title)).not.toBeNull()
  expect(screen.queryByRole("region", { name: "TMDB attribution" })).toBeNull()
  update("selected,tmdbImages")
  expect(poster()?.getAttribute("src")).toBe(posterUrl)
  update("selected,tmdbApi")
  expect(poster()).toBeNull()
  expect(screen.getByRole("region", { name: "TMDB attribution" })).not.toBeNull()
})

test("delayed catalog reads cannot undo an opt-out or a newer response", async () => {
  const title = "First snow"
  const posterUrl = "https://image.tmdb.org/t/p/w342/snow.jpg"
  render(<Poster data={{ title, posterUrl }} />)
  const response = (sources: string) => new Response("[]", { headers: { "Curatebrr-Sources": sources } })
  let finish!: (response: Response) => void
  const earlier = new Promise<Response>(resolve => {
    finish = resolve
  })
  vi.stubGlobal(
    "fetch",
    vi
      .fn()
      .mockReturnValueOnce(earlier)
      .mockResolvedValueOnce(response("selected"))
      .mockResolvedValueOnce(response("selected,tmdbImages"))
  )
  try {
    update("selected,tmdbImages")
    const slow = fetchWithSources("/api/discover")
    await act(async () => {
      await requestJSON("/api/requests")
    })
    finish(response("selected,tmdbImages"))
    await act(async () => {
      await slow
    })
    expect(screen.queryByRole("img", { name: "First snow poster" })).toBeNull()
    const olderThanSave = fetchWithSources("/api/discover")
    update("selected")
    await act(async () => {
      await olderThanSave
    })
    expect(screen.queryByRole("img", { name: "First snow poster" })).toBeNull()
  } finally {
    vi.unstubAllGlobals()
  }
})
