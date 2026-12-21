// SPDX-License-Identifier: GPL-2.0-or-later

import { readFileSync, writeFileSync } from "node:fs"
import path from "node:path"
import { DatabaseSync } from "node:sqlite"
import { plexampSession } from "../scripts/plexamp-data.mjs"

// Run on a fresh seeded instance after fixture watching.
export default async function ({ page, capture, navigate, upstream, assert, until, api, appURL }) {
  const run = JSON.parse(readFileSync(".evidence/verify/instance.json"))
  const artist = { id: 7, artistName: "Radiohead", foreignArtistId: "a74b1b7f-71a5-4011-9441-d0b5e4122711", monitored: true }
  const album = { id: 11, artistId: 7, title: "In Rainbows", foreignAlbumId: "6e335887-60ba-38f0-95af-fae7774336bf", monitored: true }
  upstream.route("GET /plex-watch/library/sections/music/all?includeGuids=1&type=8", 200, { MediaContainer: { size: 0, Metadata: [] } })
  const track = { ...plexampSession(), title: "Reckoner", grandparentTitle: artist.artistName,
    parentTitle: album.title, parentThumb: "/library/metadata/3100/thumb/1", librarySectionID: "music" }
  const artwork = [
    { type: "artist", ratingKey: "3000", title: artist.artistName, thumb: "/library/metadata/3000/thumb/1" },
    { type: "album", ratingKey: "3100", title: album.title, parentTitle: artist.artistName, thumb: track.parentThumb },
  ]
  for (const [index, item] of artwork.entries()) {
    const fixturePNG = await page.evaluate(index => {
      const canvas = document.createElement("canvas")
      canvas.width = canvas.height = 256
      const ctx = canvas.getContext("2d")
      ctx.fillStyle = index ? "#a22c42" : "#136769"
      ctx.fillRect(0, 0, 256, 256)
      ctx.fillStyle = "white"
      ctx.font = "bold 44px sans-serif"
      ctx.textAlign = "center"
      ctx.fillText(index ? "ALBUM" : "ARTIST", 128, 143)
      return canvas.toDataURL().split(",")[1]
    }, index)
    upstream.route("GET /plex-watch" + item.thumb, 200, { fixturePNG })
  }
  upstream.route("GET /lidarr/api/v1/artist", 200, [artist])
  upstream.route("GET /lidarr/api/v1/artist/lookup", 200, [artist])
  upstream.route("GET /lidarr/api/v1/album", 200, [album])
  upstream.route("GET /lidarr/api/v1/track", 200, [{ albumId: album.id, title: track.title }])
  writeFileSync(path.join(run.scratch, "streams.json"), JSON.stringify({ plex: [track], artwork }))
  const db = new DatabaseSync(path.join(run.scratch, "curatebrr.db"))
  const now = new Date().toISOString()
  const owner = db.prepare("SELECT id FROM users WHERE role='owner'").get()
  const lidarr = db.prepare("SELECT id, arr_generation FROM connections WHERE kind='lidarr'").get()
  for (const kind of ["artist", "release"]) {
    const id = kind === "artist" ? "" : album.foreignAlbumId
    db.prepare("INSERT OR IGNORE INTO music_requests VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)").run(
      kind, owner.id, lidarr.id, lidarr.arr_generation, kind + ":" + (id || artist.foreignArtistId), artist.foreignArtistId,
      id, 1, "/server/library/Music", JSON.stringify(artist), JSON.stringify(id ? album : null), "accepted", "", "", now, now, "[]")
  }
  db.close()
  await until(async () => (await api("GET", "/api/streams")).json.items.some(s => s.title === track.title), "no Plex track")
  const image = async (selector, kind) => {
    const img = page.locator(selector + ' img[src*="/api/music-art/' + kind + '/"][src*="name="]').first()
    await img.scrollIntoViewIfNeeded()
    await img.evaluate(i => i.decode())
    assert.equal(await img.evaluate(i => i.naturalWidth), 256)
  }
  const both = async (label, selector, expected) => {
    for (const width of [390, 1440]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
      await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))))
      await capture(label + "-" + width, expected, page.locator(selector).first())
    }
  }
  await page.goto(appURL + "/")
  await image(".home-stage", "track")
  await both("live", ".home-tile", "Album cover on Home")
  await page.getByRole("button", { name: /Play details for Reckoner/ }).first().scrollIntoViewIfNeeded()
  await image(".recent-play", "track")
  await both("recent", ".recent-play:has(img[src*='/music-art/track/'])", "Same album in Recently played")
  await navigate("Playing")
  await image(".stream-card", "track")
  await both("playing", ".stream-card", "Album on the active Plex stream")
  await image(".history-row", "track")
  await both("history", ".history-row:has(img[src*='/music-art/track/'])", "Album on a saved track")
  await navigate("Play stats")
  await image(".stats-body", "artist")
  await both("ranking", ".card:has(img[src*='/music-art/artist/'])", "Artist photo on the artist ranking")
  await navigate("Requests")
  await image(".saved-request", "artist")
  await image(".saved-request", "album")
  await both("requests", ".saved-request:has(img[src*='/music-art/album/'])", "Artist photo and individual release cover")
  await both("artist-request", ".saved-request:has(img[src*='/music-art/artist/'])", "Artist photo in Requests")
  await page.getByRole("link", { name: /View request: Radiohead/ }).first().click()
  await image(".title-page", "artist")
  await both("artist", ".title-page .catalog-poster", "Artist photo on the artist page")
  await page.getByText("Plays by album", { exact: true }).first().click()
  await image(".watched-album", "album")
  await both("group", ".watched-album", "Album cover in grouped plays")
  const reads = () => upstream.requests().filter(r => r.path.includes("/thumb/"))
  assert.ok(artwork.every(item => reads().some(r => r.path.endsWith(item.thumb) && r.hasCredential)))
  const count = reads().length
  for (const item of artwork) upstream.route("GET /plex-watch" + item.thumb, 503)
  await page.reload()
  await page.getByRole("heading", { name: "Radiohead", exact: true }).first().waitFor()
  await image(".title-page", "artist")
  assert.equal(reads().length, count, "cached artwork survives a Plex image outage")
}
