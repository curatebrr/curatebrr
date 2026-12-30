// Run `fixture digest-native-links` first. The API contract is the action under
// test: fetch links, rotate credentials, then resolve the previously issued links.
import { execFileSync } from "node:child_process"
import { readFileSync } from "node:fs"
import path from "node:path"
import { fileURLToPath } from "node:url"

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../..")

export default async function ({ page, context, origin, api, upstream, assert }) {
  const instance = JSON.parse(readFileSync(path.join(ROOT, ".evidence/verify/instance.json"), "utf8"))
  const column = (id, name) => execFileSync("sqlite3", ["-readonly", "-cmd", ".timeout 10000", path.join(instance.scratch, "curatebrr.db"),
    `SELECT ${name} FROM connections WHERE id = '${id}'`], { encoding: "utf8" }).trim()
  const revision = id => column(id, "revision")
  const credentialRevision = id => column(id, "credential_revision")
  await page.goto("about:blank")
  const before = upstream.requests().length
  const digest = await api("GET", "/api/activity?since=2020-01-01T00:00:00Z")
  assert.equal(digest.status, 200)
  assert.equal(upstream.requests().length, before, "digest makes no upstream request")
  const movie = digest.json.movies.find(row => row.identity === "tmdb:70001")
  assert.ok(movie, "digest fixture exists")
  const { json: connections } = await api("GET", "/api/connections")
  const servers = movie.mediaServers.filter(server => server.nativeUrl)
  assert.equal(servers.length, 2)
  upstream.route("GET /plex-video/library/sections", 200, {
    MediaContainer: { Directory: [{ key: "movies", title: "Movies", type: "movie", Location: [{ path: "/server/library/Movies" }] }] },
  })
  for (const server of servers) {
    assert.equal(new URL(server.nativeUrl, origin).searchParams.has("revision"), false)
    const connection = connections.find(row => row.id === server.connectionId)
    const oldRevision = revision(connection.id)
    const oldCredentialRevision = credentialRevision(connection.id)
    const updated = await api("PUT", `/api/connections/${connection.id}`, {
      kind: connection.kind, name: connection.name, url: connection.url,
      profileId: connection.profileId, selectedLibraries: connection.selectedLibraries,
      pathMapping: connection.pathMapping, credential: "rotated-fixture-token",
    })
    assert.equal(updated.status, 200, updated.text)
    assert.notEqual(credentialRevision(connection.id), oldCredentialRevision, "token rotation changes the credential revision")
    const expected = connection.kind === "plex"
      ? `${connection.url}/web/index.html#!/server/verify-video-machine/details?key=%2Flibrary%2Fmetadata%2Fverify-video-key`
      : `${connection.url}/item/movie-tmdb-70001`
    for (const link of [server.nativeUrl, `${server.nativeUrl}&revision=${encodeURIComponent(oldRevision)}`]) {
      const opened = await context.request.get(`${origin}${link}`, { maxRedirects: 0 })
      assert.equal(opened.status(), 302, await opened.text())
      assert.equal(opened.headers().location, expected)
      console.log(`digest-link: ${connection.kind} ${opened.status()} ${opened.headers().location}`)
    }
  }
}
