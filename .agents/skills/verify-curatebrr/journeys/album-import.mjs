// SPDX-License-Identifier: GPL-2.0-or-later

import { plexampSession } from "../scripts/plexamp-data.mjs"
import { execFileSync } from "node:child_process"
import { readFileSync } from "node:fs"
import path from "node:path"
import { fileURLToPath } from "node:url"

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../..")
const GROUP = "22222222-2222-4222-8222-222222222222"
const RELEASE = "33333333-3333-4333-8333-333333333333"
const FOLDER = "/server/library/Music/Fixture Artist/Fixture Album"

export default async function ({ page, context, origin, api, upstream, assert, wait, until, restart }) {
  const baseline = process.env.ALBUM_BASELINE === "1"
  const { json: connections } = await api("GET", "/api/connections")
  const lidarr = connections.find(c => c.name === "Music imports")
  const server = connections.find(c => c.name === "Plex Albums")
  assert.ok(lidarr && server, "run `fixture album-import` first")
  const missing = process.env.ALBUM_MISSING === "1"
  const { json: { settings, version } } = await api("GET", "/api/groups")
  const enabled = choices => Object.keys(choices.groups).filter(k => choices.groups[k].enabled)
  assert.deepEqual(enabled(settings), ["refreshes"])
  assert.equal(settings.groups.refreshes.options.confirmation, true)
  const selected = Object.keys(settings.connections).filter(id => settings.connections[id].refreshes)
  assert.deepEqual(selected.sort(), [lidarr.id, server.id].sort())
  await page.goto("about:blank")
  upstream.route("GET /plex-music/library/sections/4/refresh", 200, {})
  upstream.route("GET /lidarr/api/v1/album", 200, [
    {
      id: 8,
      title: "Fixture Album",
      foreignAlbumId: GROUP,
      statistics: { totalTrackCount: 2 },
      releases: [{ foreignReleaseId: RELEASE, trackCount: 2, monitored: true }],
    },
  ])
  upstream.route("GET /plex-music/library/sections/4/all", 200, {
    MediaContainer: {
      size: 1,
      Metadata: [
        { ratingKey: "fixture-album", type: "album", title: "Fixture Album", parentTitle: "Fixture Artist", Guid: [{ id: `mbid://${RELEASE}` }] },
      ],
    },
  })
  const tracks = size => upstream.route("GET /plex-music/library/metadata/fixture-album/children", 200, {
    MediaContainer: {
      size,
      Metadata: [
        { ratingKey: "fixture-track-1", type: "track", title: "One", index: 1, parentIndex: 1 },
        { ratingKey: "fixture-track-2", type: "track", title: "Two", index: 2, parentIndex: 1 },
      ].slice(0, size),
    },
  })
  tracks(missing ? 1 : 2)
  const payload = {
    eventType: "Download",
    artist: { id: 7, name: "Fixture Artist", path: "/server/library/Music/Fixture Artist", mbId: "11111111-1111-4111-8111-111111111111" },
    album: { id: 8, title: "Fixture Album", mbId: GROUP },
    trackFiles: [
      { id: 1, path: `${FOLDER}/01.flac`, size: 1234 },
      { id: 2, path: `${FOLDER}/02.flac`, size: 2345 },
    ],
    isUpgrade: false,
  }
  const webhookAt = new Date()
  const response = await fetch(`${origin}/webhooks/arr/${lidarr.id}`, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      Authorization: `Basic ${Buffer.from("fixture-webhook-user:fixture-webhook-password").toString("base64")}`,
    },
    body: JSON.stringify(payload),
  })
  assert.equal(response.status, 204, "Lidarr webhook accepted")
  const plex = () => upstream.requests().filter(r => r.path.startsWith("/plex-music/"))
  const refreshed = () =>
    plex().some(r => r.path.endsWith("/refresh") && new URLSearchParams(r.query).get("path") === FOLDER)
  await until(refreshed, "targeted Plex refresh after the quiet period", 200_000)
  const instance = JSON.parse(readFileSync(path.join(ROOT, ".evidence/verify/instance.json"), "utf8"))
  const database = path.join(instance.scratch, "curatebrr.db")
  const row = () => {
    // The app holds SQLite's write lock while it commits; wait it out.
    const out = execFileSync("sqlite3", ["-readonly", "-json", "-cmd", ".timeout 10000", database,
      `SELECT connection_id, release_group, server_id, artist_id, artist_name, title, confirmed_at, observed_tracks, expected_tracks, library_id FROM album_confirmations WHERE release_group = '${GROUP}'`], { encoding: "utf8" })
    return out.trim() ? JSON.parse(out)[0] : undefined
  }
  if (missing) {
    await until(() => execFileSync("sqlite3", ["-readonly", "-cmd", ".timeout 10000", database,
      `SELECT reads FROM album_checks WHERE release_group = '${GROUP}' AND retired = FALSE`], { encoding: "utf8" }).trim() === "1",
      "first incomplete check remains owed", 200_000)
    assert.equal(row(), undefined, "one track cannot confirm two")
    assert.equal(plex().length, 3)
    tracks(2)
    await restart()
  }
  if (baseline) {
    // One quiet period after the refresh, plus slack, covers any follow-up read.
    await wait(150_000)
  } else {
    await until(async () => {
      const digest = await api("GET", `/api/activity?since=${encodeURIComponent(webhookAt.toISOString())}`)
      assert.equal(digest.status, 200)
      return digest.json.albums.some(album => album.identity === GROUP)
    }, "album confirmation row", 200_000)
  }
  const seen = plex()
  const expected = ["/library/sections/4/refresh"]
  if (!baseline) expected.push("/library/sections/4/all", "/library/metadata/fixture-album/children")
  if (missing) expected.push(...expected.slice(1))
  assert.deepEqual(seen.map(r => r.path), expected.map(p => "/plex-music" + p))
  assert.equal(new URLSearchParams(seen[0].query).get("path"), FOLDER)
  if (!baseline) assert.equal(new URLSearchParams(seen[1].query).get("title"), "Fixture Album")
  if (missing) assert.match(seen[3].query, /[?&]artist\.title==Fixture\+Artist(?:&|$)/)
  for (const r of seen) console.log(`  ${r.method} ${r.path}${r.query} -> ${r.status}`)
  const lidarrCalls = upstream.requests().filter(r => r.path === "/lidarr/api/v1/album")
  assert.equal(lidarrCalls.length, baseline ? 0 : 1, "one Lidarr scope lookup per import")
  if (baseline) return
  assert.equal(new URLSearchParams(lidarrCalls[0].query).get("foreignAlbumId"), GROUP)
  assert.ok([...seen, ...lidarrCalls].every(r => r.method === "GET" && r.status === 200))
  const stored = row()
  console.log(`album-import: row ${JSON.stringify(stored)} after webhook at ${webhookAt.toISOString()}`)
  assert.ok(new Date(stored.confirmed_at) > webhookAt, "confirmed after the webhook")
  assert.equal(stored.observed_tracks, 2, "observed tracks")
  assert.equal(stored.expected_tracks, 2, "expected tracks")
  const beforeDigest = upstream.requests().length
  const digest = await api("GET", `/api/activity?since=${encodeURIComponent(webhookAt.toISOString())}`)
  assert.equal(digest.status, 200)
  assert.deepEqual(digest.json.unavailable, {})
  assert.equal(digest.json.albums.length, 1)
  const album = digest.json.albums[0]
  assert.equal(album.connectionId, stored.connection_id)
  assert.equal(album.identity, stored.release_group)
  assert.equal(album.title, stored.title)
  assert.deepEqual(album.artist, { identity: stored.artist_id, name: stored.artist_name })
  assert.equal(new Date(album.confirmedAt).getTime(), new Date(stored.confirmed_at).getTime())
  assert.equal(album.arrUrl, `${lidarr.url}/album/${GROUP}`)
  assert.equal(album.mediaServers.length, 1)
  assert.equal(album.mediaServers[0].connectionId, stored.server_id)
  assert.ok(album.mediaServers[0].nativeUrl)
  assert.equal(stored.library_id, "4")
  assert.equal(upstream.requests().length, beforeDigest, "digest makes no upstream request")
  console.log(`album-digest: ${JSON.stringify(album)}`)
  upstream.route("GET /plex-music/identity", 200, { MediaContainer: { machineIdentifier: "verify-album-machine" } })
  const beforeFollow = plex().length
  const opened = await context.request.get(`${origin}${album.mediaServers[0].nativeUrl}`, { maxRedirects: 0 })
  assert.equal(opened.status(), 302, await opened.text())
  assert.equal(opened.headers().location, `${server.url}/web/index.html#!/server/verify-album-machine/details?key=%2Flibrary%2Fmetadata%2Ffixture-album`)
  const follow = plex().slice(beforeFollow)
  assert.equal(follow.length, 2, "one filtered album read and one server identity read")
  assert.equal(follow[0].path, "/plex-music/library/sections/4/all")
  if (missing) assert.match(follow[0].query, /[?&]artist\.title==Fixture\+Artist(?:&|$)/)
  else assert.equal(new URLSearchParams(follow[0].query).get("title"), "Fixture Album")
  assert.equal(follow[1].path, "/plex-music/identity")
  console.log(`album-link: ${opened.status()} ${opened.headers().location}; Plex requests ${follow.length}`)

  const again = await context.request.get(origin + album.mediaServers[0].nativeUrl, { maxRedirects: 0 })
  assert.equal(again.status(), 302)
  assert.equal(again.headers().location, opened.headers().location)
  assert.deepEqual(plex().slice(beforeFollow + 2).map(r => [r.path, r.query]), follow.map(r => [r.path, r.query]))

  const track = { ...plexampSession(), title: "One", grandparentTitle: "Fixture Artist", parentTitle: "Fixture Album",
    librarySectionID: "4", parentThumb: "/library/metadata/3100/thumb/1" }
  const container = items => ({ MediaContainer: { size: items.length, Metadata: items } })
  upstream.route("GET /plex-music/status/sessions", 200, container([track]))
  upstream.route("GET /plex-music/library/metadata/3120", 200, container([track]))
  const fixturePNG = await page.evaluate(() => document.createElement("canvas").toDataURL().split(",")[1])
  upstream.route("GET /plex-music" + track.parentThumb, 200, { fixturePNG })
  settings.groups.refreshes.enabled = false
  settings.groups.playback.enabled = true
  settings.groups.playback.options.recording = false
  settings.connections[server.id].playback = true
  settings.connections[server.id].refreshes = false
  settings.connections[lidarr.id].refreshes = false
  assert.equal((await api("PUT", "/api/groups", { settings, version })).status, 200)
  await restart()
  const saved = (await api("GET", "/api/groups")).json.settings
  assert.deepEqual(enabled(saved), ["playback"])
  assert.deepEqual(saved.connections, settings.connections)
  let stream
  await until(async () => {
    stream = (await api("GET", "/api/streams")).json.items.find(s => s.title === "One")
    return stream
  }, "Plex track in Playback alone")
  assert.equal(stream.artistId, null)
  assert.ok(stream.posterUrl)
  for (const expected of [["/identity", "/library/metadata/3120", track.parentThumb], []]) {
    const before = plex().length
    const cover = await context.request.get(origin + stream.posterUrl)
    assert.equal(cover.status(), 200)
    assert.equal((await cover.body()).toString("base64"), fixturePNG)
    assert.deepEqual(plex().slice(before).filter(r => r.path !== "/plex-music/status/sessions").map(r => r.path),
      expected.map(p => "/plex-music" + p))
  }
  assert.deepEqual(upstream.requests().filter(r => !r.path.startsWith("/plex-music/")), lidarrCalls)
  console.log("Playback alone after restart, album cover cold 3 Plex reads, warm 0, Lidarr 0")
}
