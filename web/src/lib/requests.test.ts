import { APIRequestError } from "@/lib/ui-api"
import { afterEach, expect, test, vi } from "vitest"
import { arrTitleHref, requestTarget, resolvedRequestDefaults, submitCollectionRequest } from "@/lib/requests"

afterEach(() => vi.unstubAllGlobals())

test.each([
  ["https://radarr.example", "movie", "arrival-329865", "https://radarr.example/movie/arrival-329865"],
  ["https://radarr.example/", "movie", "arrival-329865", "https://radarr.example/movie/arrival-329865"],
  [
    "https://user:secret@radarr.example/base?token=value#private",
    "movie",
    "arrival-329865",
    "https://radarr.example/base/movie/arrival-329865",
  ],
  ["http://sonarr.example/base/", "tv", "example-1234", "http://sonarr.example/base/series/example-1234"],
  ["https://radarr.example/base", "movie", "arrival/329865", "https://radarr.example/base/movie/arrival%2F329865"],
  ["javascript:alert(1)", "movie", "arrival-329865", undefined],
  ["not a URL", "tv", "example-1234", undefined],
  ["https://sonarr.example", "tv", "", undefined],
] as const)("Arr title link validates the URL and returned slug for %s", (connectionURL, kind, slug, expected) => {
  expect(arrTitleHref(connectionURL, kind, slug)).toBe(expected)
})

test.each([
  ["standard", { qualityProfileId: 7, rootFolderPath: "/anime" }, { qualityProfileId: 4, rootFolderPath: "/tv" }],
  ["anime", undefined, { qualityProfileId: 4, rootFolderPath: "/tv" }],
  ["anime", { qualityProfileId: 7, rootFolderPath: "/anime" }, { qualityProfileId: 7, rootFolderPath: "/anime" }],
  ["anime", { qualityProfileId: 0, rootFolderPath: "/anime" }, { qualityProfileId: 4, rootFolderPath: "/anime" }],
  ["anime", { qualityProfileId: 7, rootFolderPath: "" }, { qualityProfileId: 7, rootFolderPath: "/tv" }],
])("request target resolves %s per field", (seriesType, anime, expected) => {
  expect(requestTarget({ qualityProfileId: 4, rootFolderPath: "/tv", anime }, seriesType)).toEqual(expected)
})

test("request defaults preselect sole options and retain saved targets", () => {
  const options = {
    qualityProfiles: [{ id: 4, name: "HD" }],
    rootFolders: [{ id: 1, path: "/movies" }],
    defaults: { qualityProfileId: 0, rootFolderPath: "" },
  }
  expect(resolvedRequestDefaults(options)).toEqual({ qualityProfileId: 4, rootFolderPath: "/movies" })
  expect(
    resolvedRequestDefaults({ ...options, qualityProfiles: [...options.qualityProfiles, { id: 7, name: "4K" }] })
  ).toEqual({ qualityProfileId: 0, rootFolderPath: "/movies" })
  expect(
    resolvedRequestDefaults({ ...options, defaults: { qualityProfileId: 9, rootFolderPath: "/retired" } })
  ).toEqual({ qualityProfileId: 9, rootFolderPath: "/retired" })
})

test("collection submit surfaces the TMDB unavailable reason", async () => {
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response(JSON.stringify({ status: "unavailable", reason: "TMDB collection unavailable" }), {
        headers: { "Content-Type": "application/json" },
      })
  )
  const submission = submitCollectionRequest(1, "c", 10, { qualityProfileId: 4, rootFolderPath: "/movies" })
  await expect(submission).rejects.toBeInstanceOf(APIRequestError)
  await expect(submission).rejects.toThrow("TMDB collection unavailable")
})
