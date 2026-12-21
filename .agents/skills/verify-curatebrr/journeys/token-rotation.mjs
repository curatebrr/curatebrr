// Run `fixture token-rotation` first.
export default async function ({ context, origin, api, upstream, assert }) {
  const { json: connections } = await api("GET", "/api/connections")
  const selected = connections.filter(c => c.kind === "silo" || c.name.startsWith("Rotation "))
  assert.equal(selected.length, 3)
  for (const c of selected) {
    const prefix = new URL(c.url).pathname
    if (c.kind === "silo") {
      upstream.route(`GET ${prefix}/api/v2/libraries`, 200, { items: [...c.libraries].reverse().map(l => ({ id: l.id, name: l.name, type: l.type, paths: l.paths })) })
    } else {
      upstream.route(`GET ${prefix}/library/sections`, 200, { MediaContainer: { Directory: [...c.libraries].reverse().map(l => ({ key: l.id, title: l.name, type: l.type, Location: l.paths.map(path => ({ path })) })) } })
    }
  }
  upstream.route("GET /silo/api/v2/catalog/items/movie-tmdb-70001", 200, { content_id: "movie-tmdb-70001", type: "movie" })
  upstream.route("GET /silo/api/v2/catalog/items/series-tvdb-1234", 200, { content_id: "series-tvdb-1234", type: "series" })
  upstream.route("GET /plex-video/library/sections/tv/all", 200, { MediaContainer: { size: 1, Metadata: [{ ratingKey: "verify-show", Guid: [{ id: "tvdb://1234" }] }] } })
  upstream.route("GET /plex-music/library/sections/music/all", 200, { MediaContainer: { size: 1, Metadata: [{ ratingKey: "verify-album", type: "album", title: "Fixture Album", parentTitle: "Fixture Artist", Guid: [{ id: "mbid://33333333-3333-4333-8333-333333333333" }] }] } })
  upstream.route("GET /plex-music/identity", 200, { MediaContainer: { machineIdentifier: "verify-album-machine" } })
  const digest = async () => {
    const result = await api("GET", "/api/activity?since=2000-01-01T00:00:00Z")
    assert.equal(result.status, 200)
    assert.ok(result.json.movies.some(x => x.identity === "tmdb:70001"))
    assert.ok(result.json.episodes.some(x => x.identity === "tvdb:1234"))
    assert.ok(result.json.albums.some(x => x.identity === "22222222-2222-4222-8222-222222222222"))
    return result.json
  }
  const before = await digest()
  const links = value => [...value.movies, ...value.episodes, ...value.albums].filter(x => ["tmdb:70001", "tvdb:1234", "22222222-2222-4222-8222-222222222222"].includes(x.identity)).flatMap(x => x.mediaServers.map(s => s.nativeUrl).filter(Boolean))
  const checkLinks = async value => {
    for (const link of links(value)) {
      const response = await context.request.get(`${origin}${link}`, { maxRedirects: 0 })
      assert.equal(response.status(), 302, `${link}: ${await response.text()}`)
      assert.ok(response.headers().location)
    }
  }
  await checkLinks(before)
  for (const c of selected) {
    const result = await api("PUT", `/api/connections/${c.id}`, { kind: c.kind, name: c.name, url: c.url, profileId: c.profileId, pathMapping: c.pathMapping, selectedLibraries: c.selectedLibraries, credential: "fixture-rotated-token" })
    assert.equal(result.status, 200, result.text)
    const after = await digest()
    assert.deepEqual(after, before, `${c.name} rotation preserves the digest`)
    await checkLinks(after)
    console.log(`VERIFIED ${c.name}: same movie, episodes, album, and redirects after token rotation`)
  }
  assert.ok(links(before).length >= 5)
}
