import assert from "node:assert/strict"

export default async function ({ page, navigate, context, origin, api, upstream }) {
  await upstream.route("GET /silo/api/v2/catalog/items/movie-tmdb-70001", 200, {
    content_id: "movie-tmdb-70001",
    type: "movie",
  })
  await navigate("Activity")
  const before = (await upstream.requests()).length
  const digest = await api("GET", "/api/activity?since=2000-01-01T00:00:00Z")
  assert.equal(digest.status, 200)
  assert.equal((await upstream.requests()).length, before, "digest makes no upstream request")
  const title = digest.json.movies.find((movie) => movie.identity === "tmdb:70001")
  assert.ok(title, "run fixture digest-native-links first")
  assert.equal(title.mediaServers.length, 2)
  for (const server of title.mediaServers) {
    const response = await context.request.get(origin + server.nativeUrl, { maxRedirects: 0 })
    const expected = server.kind === "silo"
      ? `${server.url}/item/movie-tmdb-70001`
      : `${server.url}/web/index.html#!/server/verify-video-machine/details?key=%2Flibrary%2Fmetadata%2Fverify-video-key`
    assert.equal(response.status(), 302)
    assert.equal(response.headers().location, expected)
    console.log(`${server.kind}: 302 Location ${response.headers().location}`)
  }
  assert.deepEqual(Object.keys(digest.json.unavailable), [], "no digest kind is unavailable")
}
