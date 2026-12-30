#!/usr/bin/env node
import { startProxy, proxyAuth } from "./swizzin.mjs"
import { plexampSession } from "./plexamp-data.mjs"
import { tautulliPage } from "./tautulli-data.mjs"
// SPDX-License-Identifier: GPL-2.0-or-later
//
// Live-instance helper for the verify-curatebrr skill. It runs one isolated
// curatebrr per checkout against a loopback upstream stub, drives it with
// headless Playwright and keeps evidence under .evidence/verify/.
// Usage is in ../SKILL.md. Verification scaffolding only; never used by the app.

import assert from "node:assert/strict"
import { execFileSync, spawn } from "node:child_process"
import { createHash } from "node:crypto"
import { once } from "node:events"
import { appendFileSync, existsSync, mkdirSync, openSync, readFileSync, writeFileSync } from "node:fs"
import { copyFile, mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises"
import http from "node:http"
import https from "node:https"
import net from "node:net"
import { homedir, tmpdir } from "node:os"
import path from "node:path"
import { fileURLToPath, pathToFileURL } from "node:url"

const SCRIPT = fileURLToPath(import.meta.url)
const SKILL = path.resolve(path.dirname(SCRIPT), "..")
const ROOT = path.resolve(SKILL, "../../..")
const STATE_DIR = path.join(ROOT, ".evidence/verify")
const INSTANCE = path.join(STATE_DIR, "instance.json")
const OWNER = { username: "owner", password: "test-only-owner-password" }
const PLAYWRIGHT_DEFAULT = path.join(homedir(), ".cache/curatebrr-verify/playwright/node_modules/playwright")
const WAIT_MS = 10_000

const [command, ...args] = process.argv.slice(2)
const flag = name => args.includes(name)
const option = name => {
  const index = args.indexOf(name)
  return index >= 0 ? args[index + 1] : undefined
}

function fail(message) {
  console.error(`verify: ${message}`)
  process.exit(1)
}
function git(...parameters) {
  return execFileSync("git", parameters, { cwd: ROOT, encoding: "utf8" }).trim()
}
function sha256(file) {
  return createHash("sha256").update(readFileSync(file)).digest("hex")
}
function buildRevision(binary) {
  const info = execFileSync("go", ["version", "-m", binary], { encoding: "utf8" })
  const field = name => info.match(new RegExp(`\\bvcs\\.${name}=(\\S+)`))?.[1]
  return { revision: field("revision") ?? "unknown", dirty: field("modified") === "true" }
}
function startTime(pid) {
  const stat = readFileSync(`/proc/${pid}/stat`, "utf8")
  return stat.slice(stat.lastIndexOf(")") + 2).split(" ")[19]
}
function claim(child, scratch) {
  return { pid: child.pid, scratch, startTime: startTime(child.pid) }
}
function owned(entry) {
  if (!entry?.pid) return false
  try {
    process.kill(entry.pid, 0)
    const cmdline = readFileSync(`/proc/${entry.pid}/cmdline`, "utf8")
    return cmdline.includes(entry.scratch) && startTime(entry.pid) === entry.startTime
  } catch {
    return false
  }
}
function readInstance() {
  if (!existsSync(INSTANCE)) return undefined
  return JSON.parse(readFileSync(INSTANCE, "utf8"))
}
function requireInstance() {
  const instance = readInstance()
  if (!instance) fail("no instance for this checkout; run `verify.mjs start` first")
  return instance
}
const wait = ms => new Promise(resolve => setTimeout(resolve, ms))
async function until(predicate, message, timeout = 30_000) {
  const deadline = Date.now() + timeout
  while (Date.now() < deadline) {
    if (await predicate()) return
    await wait(150)
  }
  throw new Error(message)
}
async function get(url, init = {}) {
  return fetch(url, { ...init, signal: AbortSignal.timeout(WAIT_MS) })
}
function stamp() {
  return new Date().toISOString().replace(/[-:]/g, "").replace("T", "-").slice(0, 15)
}


// TMDB as `start --tmdb` serves it: trending TV and movies, upcoming movies, and the details
// a title page asks for. Posters point at image.tmdb.org, which `drive` answers in the browser.
const TMDB = {
  tv: [
    { id: 95396, name: "Severance", tvdb: 371980 },
    { id: 100088, name: "The Last of Us", tvdb: 392256 },
    { id: 250307, name: "The Pitt", tvdb: 448176 },
  ],
  movies: [
    { id: 1233413, title: "Sinners" },
    { id: 1054867, title: "One Battle After Another" },
    { id: 1062722, title: "Frankenstein" },
  ],
  upcoming: [{ id: 1084242, title: "Zootopia 2" }],
  // Titles the watching fixture plays, so their title pages have details.
  played: [
    { id: 329865, title: "Arrival" },
    { id: 693134, title: "Dune: Part Two" },
  ],
}
function tmdbResponse(endpoint) {
  const ok = body => ({ status: 200, body })
  const poster = id => `/verify-${id}.jpg`
  const movies = [...TMDB.movies, ...TMDB.upcoming, ...TMDB.played]
  if (endpoint === "/3/configuration")
    return ok({ images: { secure_base_url: "https://image.tmdb.org/t/p/", poster_sizes: ["w342"], backdrop_sizes: ["w780", "w1280", "original"] } })
  if (endpoint === "/3/trending/tv/day") return ok({ results: TMDB.tv.map(item => ({ id: item.id, name: item.name, overview: "", poster_path: poster(item.id) })) })
  if (endpoint === "/3/trending/movie/day") return ok({ results: TMDB.movies.map(item => ({ id: item.id, title: item.title, overview: "", poster_path: poster(item.id) })) })
  if (endpoint === "/3/movie/upcoming") return ok({ results: TMDB.upcoming.map(item => ({ id: item.id, title: item.title, overview: "", poster_path: poster(item.id) })) })
  const external = endpoint.match(/^\/3\/tv\/(\d+)\/external_ids$/)
  if (external) return ok({ tvdb_id: TMDB.tv.find(item => String(item.id) === external[1])?.tvdb ?? null })
  const find = endpoint.match(/^\/3\/find\/(\d+)$/)
  if (find) return ok({ tv_results: TMDB.tv.filter(item => String(item.tvdb) === find[1]).map(item => ({ id: item.id })) })
  const show = TMDB.tv.find(item => endpoint === `/3/tv/${item.id}`)
  if (show)
    return ok({ id: show.id, name: show.name, overview: "", first_air_date: "2022-02-18", number_of_seasons: 2, poster_path: poster(show.id), external_ids: { tvdb_id: show.tvdb } })
  const movie = movies.find(item => endpoint === `/3/movie/${item.id}`)
  if (movie) return ok({ id: movie.id, title: movie.title, overview: "", release_date: "2025-04-18", poster_path: poster(movie.id) })
  return { status: 404, body: { status_code: 34 }, unexpected: true }
}

function upstreamResponse(scratch, request, address) {
  const routes = existsSync(path.join(scratch, "routes.json"))
    ? JSON.parse(readFileSync(path.join(scratch, "routes.json"), "utf8"))
    : {}
  const key = `${request.method} ${address.pathname}`
  const override =
    routes[key + address.search] ??
    routes[key] ??
    Object.entries(routes).find(([pattern]) => pattern.endsWith("*") && key.startsWith(pattern.slice(0, -1)))?.[1]
  if (override) return override
  const manifestFile = path.join(scratch, "fixture.json")
  const manifest = existsSync(manifestFile) ? JSON.parse(readFileSync(manifestFile, "utf8")) : { titles: [] }
  const titles = kind =>
    manifest.titles
      .filter(title => title.kind === kind)
      .map(title => ({
        id: title.id,
        title: title.title,
        path: title.path,
        hasFile: title.files?.length > 0,
        ...(title.files?.length ? { movieFile: title.files[0] } : {}),
      }))
  const endpoint = address.pathname
  const ok = value => ({ status: 200, body: value })
  if (endpoint === "/__verify/ping") return ok({ ok: true })
  if (/^\/(emby|jellyfin)\/Users\/AuthenticateByName$/.test(endpoint)) {
    const ServerId = "a".repeat(32)
    return ok({ AccessToken: "fixture", ServerId, User: { Id: "b".repeat(32), ServerId } })
  }
  if (/^\/(emby|jellyfin)\/Sessions\/Logout$/.test(endpoint)) return { status: 204 }
  if (endpoint.startsWith("/emby/")) {
    if (request.headers["x-emby-token"] !== "fixture") return { status: 401 }
    const ServerId = "a".repeat(32)
    const Id = "b".repeat(32)
    const Guid = "c".repeat(32)
    if (endpoint === "/emby/System/Info") return ok({ Id: ServerId, Version: "4.10.3.0" })
    if (endpoint === `/emby/Users/${Id}`)
      return ok({ Id, ServerId, Name: "Mara", Policy: { IsAdministrator: false, EnableAllFolders: false, EnabledFolders: [Guid] } })
    if (endpoint === `/emby/Users/${Id}/Views`)
      return ok({ Items: [{ Id: "3", Guid, ServerId, Name: "CuratebrrLab", Type: "CollectionFolder", CollectionType: "homevideos" }] })
  }
  if (["/jellyfin/System/Info", "/jellyfin/UserViews", "/jellyfin/Users/Me"].includes(endpoint)) {
    const ServerId = "a".repeat(32)
    const Id = "c".repeat(32)
    if (request.headers.authorization !== 'MediaBrowser Token="fixture"') return { status: 401 }
    if (endpoint === "/jellyfin/System/Info")
      return ok({ ProductName: "Jellyfin Server", Version: "12.4.0", Id: ServerId })
    if (endpoint === "/jellyfin/Users/Me")
      return ok({ Id: "b".repeat(32), ServerId, Name: "Mara", Policy: { IsAdministrator: false, EnableAllFolders: false, EnabledFolders: [Id] } })
    return ok({ Items: [{ Id, ServerId, Name: "CuratebrrLab", Type: "CollectionFolder",
      CollectionType: "homevideos", Path: "/config/root/default/CuratebrrLab" }] })
  }
  if (endpoint === "/tautulli/api/v2") {
    const file = path.join(scratch, "tautulli.json")
    const config = existsSync(file) ? JSON.parse(readFileSync(file, "utf8")) : { count: 2500 }
    if (config.error) return { status: 503, body: { error: "Tautulli fixture error" } }
    if (address.searchParams.get("cmd") === "get_server_info") return ok({ response: { result: "success", data: { pms_identifier: config.serverId || "tautulli-plex" } } })
    if (address.searchParams.get("cmd") === "get_users") return ok({ response: { result: "success", data: [{ user_id: "9001", is_admin: 1 }, { user_id: 42, is_admin: "0" }] } })
    const start = Number(address.searchParams.get("start") || 0)
    if (config.failOffset === start) return { status: 503, body: {} }
    return ok({ response: { result: "success", data: tautulliPage(config, start) } })
  }
  if (endpoint === "/plex-tautulli/library/sections") return ok({ MediaContainer: { Directory: [{ key: "music", title: "Music", type: "artist", Location: [{ path: "/server/library/Music" }] }] } })
  if (endpoint === "/plex-tautulli/identity") return ok({ MediaContainer: { machineIdentifier: "tautulli-plex" } })
  if (endpoint === "/plex-tautulli/status/sessions") return ok({ MediaContainer: { size: 0, Metadata: [] } })
  if (endpoint === "/plex-tautulli/status/sessions/history/all") {
    const after = Number(address.searchParams.get("viewedAt>") || 0)
    const before = Number(address.searchParams.get("viewedAt<") || 2000000000)
    const config = existsSync(path.join(scratch, "tautulli.json")) ? JSON.parse(readFileSync(path.join(scratch, "tautulli.json"), "utf8")) : { count: 2500 }
    const count = config.count
    const all = []
    for (let i = 0; i < count; i += 3) { const at = 1700000000 + i * 100 + 50; if (at > after && at < before) all.push({ ratingKey: "100", accountID: i % 2 === 0 ? 1 : 42, viewedAt: at }) }
    if (config.modernEpisodes) for (const [ratingKey, index] of [["2001", 1], ["2002", 4]]) {
      const viewedAt = 1700000000 + index * 100 + 50
      if (viewedAt > after && viewedAt < before) all.push({ ratingKey, accountID: index % 2 === 0 ? 1 : 42, viewedAt })
    }
    const offset = Number(address.searchParams.get("X-Plex-Container-Start") || 0)
    const Metadata = all.slice(offset, offset + 1000)
    return ok({ MediaContainer: { size: Metadata.length, totalSize: all.length, offset, Metadata } })
  }
  if (endpoint.startsWith("/plex-tautulli/library/metadata/")) {
    const modern = {
      "2001": { type: "episode", librarySectionID: 2, librarySectionTitle: "TV Shows", guid: "plex://episode/5ea3e26f", grandparentRatingKey: "3000", parentIndex: 1, index: 1 },
      "2002": { type: "episode", guid: "com.plexapp.agents.thetvdb://393189/1/2", grandparentRatingKey: "3000", parentIndex: 1, index: 2 },
      "3000": { type: "show", guid: "plex://show/andor", Guid: [{ id: "tvdb://393189" }] },
    }
    return ok({ MediaContainer: { Metadata: endpoint.split("/").at(-1).split(",").filter(key => key !== "102").map(ratingKey => ({ ratingKey, ...modern[ratingKey] })) } })
  }
  if (endpoint === "/silo/api/v2/admin/history-imports/runs") return ok({ items: [{ source_type: "plex", history_created: 2 }], page: { has_more: false } })
  if (endpoint.startsWith("/tmdb/")) return tmdbResponse(endpoint.slice("/tmdb".length))
  if (endpoint.startsWith("/plex-down/")) return { status: 503, body: { error: "seeded Plex Music outage" } }
  if (endpoint === "/silo/api/v2/system/identity") return ok({ server_id: "verify-silo-installation" })
  if (endpoint === "/silo/api/v2/admin/playback-history/capabilities")
    return { status: 404, body: { error: "build-1353 has no capabilities endpoint" } }
  if (endpoint === "/silo/api/v2/admin/playback-history") {
    const file = path.join(scratch, "watch-history.json")
    const { count = 0 } = existsSync(file) ? JSON.parse(readFileSync(file, "utf8")) : {}
    const after = address.searchParams.get("ended_after")
    const offset = Number(address.searchParams.get("cursor") || 0)
    const limit = Math.min(Number(address.searchParams.get("limit") || 50), 200)
    const base = Date.parse("2026-01-01T00:00:00Z")
    const oldest = after ? Math.max(0, Math.ceil((Date.parse(after) - base) / 1000)) : 0
    const size = Math.max(0, count - oldest)
    const items = []
    for (let index = offset; index < Math.min(size, offset + limit); index++) {
      const n = count - index - 1
      items.push({
        session_id: `watch-${n}`, user_id: "1", username: "owner", profile_id: "admin-profile", profile_name: "Owner",
        media_item_id: "movie-tmdb-70001", media_file_id: "42", media_title: "Existing movie", media_type: "movie",
        play_method: "direct_play", started_at: new Date(base + n * 1000 - 60_000).toISOString(),
        ended_at: new Date(base + n * 1000).toISOString(), watched_seconds: 60, duration_seconds: 120,
        completed: false, series_title: "", season_number: null, episode_number: null,
      })
    }
    const more = offset + items.length < size
    return ok({ items, page: { has_more: more, next_cursor: more ? String(offset + items.length) : null } })
  }
  if (endpoint.endsWith("/api/v2/system/info")) return ok({ server_version: "v0.9.4-fixture" })
  // plex.tv's PIN sign-in, behind `start --plex-tv`. The PIN stays pending until a journey routes
  // its check to an authToken; the account owns the watching fixture's Plex server.
  if (endpoint === "/plextv/api/v2/pins" && request.method === "POST") return { status: 201, body: { id: 4242, code: "VERIFYPIN", expiresIn: 1800, authToken: null } }
  if (endpoint === "/plextv/api/v2/pins/4242") return ok({ id: 4242, code: "VERIFYPIN", authToken: null })
  if (endpoint === "/plextv/api/v2/users/signout" && request.method === "DELETE")
    return { status: request.headers["x-plex-token"] === "verify-user-token" ? 204 : 401 }
  if (endpoint === "/plextv/api/v2/user") return ok({ id: 9001, uuid: "verify-uuid", username: "soren", title: "Soren" })
  if (endpoint === "/plextv/api/v2/resources")
    return ok([
      { name: "Plex Watch", clientIdentifier: "verify-watch-machine", provides: "server", owned: true },
      { name: "Friend's Plex", clientIdentifier: "verify-friend-machine", provides: "server", owned: false },
      { name: "Soren's iPhone", clientIdentifier: "verify-phone", provides: "client,player", owned: true },
    ])
  // Silo device pairing, which only links an account (Silo is link-only). The request stays
  // pending until a journey routes its poll to approved with the paired token below; that token
  // reads the account's own profiles.
  if (endpoint === "/silo/api/v2/auth/device/start")
    return {
      status: 201,
      body: {
        device_code: "verify-device-code", user_code: "4821 7730", match_code: "", device_name: "curatebrr", device_platform: "Web",
        verification_uri: `http://${request.headers.host}/silo/pair`, verification_uri_complete: `http://${request.headers.host}/silo/pair?code=48217730`,
        expires_at: new Date(Date.now() + 10 * 60_000).toISOString(), expires_in: 600, interval: 1, client_purpose: "device_login", temporary: false,
      },
    }
  if (endpoint === "/silo/api/v2/auth/device/poll") return ok({ status: "pending", poll_after: 1, opened: false, profile_id: "", profile_token: "", temporary: false })
  if (endpoint === "/silo/api/v2/auth/device/cancel") return ok({ status: "canceled" })
  // Only the token a journey's approved pairing issued may log out; anything else is refused.
  if (endpoint === "/silo/api/v2/auth/logout") return { status: request.headers.authorization === "Bearer verify-paired-token" ? 204 : 401 }
  if (endpoint === "/silo/api/v2/profiles" && request.headers.authorization === "Bearer verify-paired-token")
    return ok({ items: [{ id: "p-soren", name: "Soren", is_primary: true }, { id: "p-office", name: " SOREN " }, { id: "p-kids", name: "Kids" }], avatar_upload_enabled: false })
  if (endpoint === "/silo/api/v2/profiles")
    return ok({ items: [{ id: "admin-profile", name: "Owner", is_primary: true }], avatar_upload_enabled: false })
  if (endpoint === "/silo/api/v2/libraries")
    return ok({
      items: [
        { id: "movies", name: "Movies", type: "movies", paths: ["/server/library/Movies"] },
        { id: "tv", name: "TV Shows", type: "series", paths: ["/server/library/TV Shows"] },
      ],
    })
  const additionsFile = path.join(scratch, "additions.json")
  const section = endpoint.match(/^\/plex-[^/]+\/library\/sections\/([^/]+)\/all$/)?.[1]
  const q = address.searchParams
  if (request.method === "GET" && section && q.get("X-Plex-Container-Start") === "0" && q.get("X-Plex-Container-Size") === "0") {
    const totalSize = { movies: { 1: 594 }, tv: { 2: 19, 3: 32, 4: 467 }, music: { 8: 136, 9: 1225, 10: 17599 } }[section]?.[q.get("type")]
    if (totalSize === undefined) return { status: 400, unexpected: true }
    const file = path.join(scratch, "counts.json")
    const counts = existsSync(file) ? JSON.parse(readFileSync(file, "utf8")) : {}
    if (counts.down) return { status: 503, body: {} }
    return { ...ok({ MediaContainer: { size: 0, totalSize } }), delayMs: counts.delayMs }
  }
  if (request.method === "GET" && endpoint === "/silo/api/v2/catalog" && q.get("limit") === "1" && q.get("skip_total") === "false") {
    const total = { movies: { movie: 594 }, tv: { series: 172, episode: 4961 } }[q.get("library_id")]?.[q.get("type")]
    if (total === undefined) return { status: 400, unexpected: true }
    return ok({ items: [{ type: q.get("type") }], page: { has_more: true, next_cursor: "unused" }, total, total_exact: true })
  }
  const plexType = { movies: "1", tv: "4", music: "9" }[section]
  const recentPlex = plexType && address.searchParams.get("type") === plexType && address.searchParams.get("sort") === "addedAt:desc"
  if (recentPlex || (endpoint === "/silo/api/v2/catalog" && address.searchParams.get("sort") === "-added_at")) {
    const additions = existsSync(additionsFile) ? JSON.parse(readFileSync(additionsFile, "utf8")) : {}
    if (additions.down) return { status: 503, body: {} }
    if (endpoint === "/silo/api/v2/catalog") {
      const items = additions.silo?.[address.searchParams.get("library_id")] ?? []
      return { ...ok({ items, page: { has_more: false } }), delayMs: additions.delayMs }
    }
    const items = additions.plex?.[section] ?? []
    return ok({ MediaContainer: { size: items.length, Metadata: items } })
  }
  if (endpoint === "/silo/api/v2/catalog") return ok({ items: [], page: { has_more: false } })
  if (endpoint === "/silo/api/v2/catalog/items/movie-tmdb-70001")
    return ok({ content_id: "movie-tmdb-70001", type: "movie", tmdb_id: "70001", versions: [{ file_path: "/server/library/Movies/Library copy/held.mkv", file_size: 24 }] })
  if (endpoint.startsWith("/silo/api/v2/catalog/items/")) return ok({ versions: [] })
  if (endpoint === "/radarr/api/v3/movie/lookup" && ["Existing movie", "tmdb:70001"].includes(address.searchParams.get("term")))
    return ok([{ id: 9001, tmdbId: 70001, title: "Existing movie", titleSlug: "existing-movie", year: 2026, hasFile: true }])
  const streamsFile = path.join(scratch, "streams.json")
  const live = existsSync(streamsFile) ? JSON.parse(readFileSync(streamsFile, "utf8")) : null
  if (endpoint === "/silo/api/v2/admin/sessions") {
    if (live?.siloDown) return { status: 503, body: { error: "fixture Silo outage" } }
    return { ...ok({ items: live?.silo ?? [], page: { next_cursor: null, has_more: false } }), delayMs: live?.siloDelayMs }
  }
  if (live && endpoint === "/plex-watch/status/sessions") return ok({ MediaContainer: { size: live.plex?.length ?? 0, Metadata: live.plex ?? [] } })
  if (live && endpoint === "/plex-watch/status/sessions/history/all") return ok({ MediaContainer: { size: 0, totalSize: 0, offset: 0, Metadata: [] } })
  if (live && endpoint.startsWith("/plex-watch/library/metadata/")) {
    const key = endpoint.split("/").at(-1)
    const item = (live.plex ?? []).find(session => session.ratingKey === key || session.grandparentRatingKey === key)
    if (item) return ok({ MediaContainer: { Metadata: [item.grandparentRatingKey === key ? { ratingKey: key, type: "show", title: item.grandparentTitle, Guid: item.seriesGuid ?? [] } : item] } })
  }
  if (endpoint === "/plex-watch/library/sections/music/all" && address.searchParams.has("title")) {
    const item = live?.artwork?.find(row => row.title === address.searchParams.get("title"))
    return ok({ MediaContainer: { size: item ? 1 : 0, Metadata: item ? [item] : [] } })
  }
  if (endpoint === "/plex-watch/library/sections") return ok({ MediaContainer: { Directory: [{ key: "music", title: "Music", type: "artist", Location: [{ path: "/server/library/Music" }] }] } })
  if (endpoint === "/plex-watch/identity") return ok({ MediaContainer: { machineIdentifier: "verify-watch-machine" } })
  if (endpoint === "/plex-watch/status/sessions/history/all") {
    const script = JSON.parse(readFileSync(path.join(scratch, "plex-watch.json"), "utf8"))
    if (script.plexamp) {
      const items = (script.viewed || []).filter(item => item.ratingKey === address.searchParams.get("metadataItemID") && String(item.accountID) === address.searchParams.get("accountID") && item.viewedAt > Number(address.searchParams.get("viewedAt>")) && item.viewedAt < Number(address.searchParams.get("viewedAt<")))
      return ok({ MediaContainer: { size: items.length, totalSize: items.length, offset: 0, Metadata: items } })
    }
    const viewedAt = Math.floor((script.startedAt + 350000) / 1000)
    const include = address.searchParams.get("metadataItemID") === "track-1" && address.searchParams.get("accountID") === "42" && viewedAt > Number(address.searchParams.get("viewedAt>")) && viewedAt < Number(address.searchParams.get("viewedAt<"))
    const items = include ? [{ ratingKey: "track-1", accountID: 42, viewedAt }] : []
    return ok({ MediaContainer: { size: items.length, totalSize: items.length, offset: 0, Metadata: items } })
  }
  if (endpoint === "/plex-watch/status/sessions") {
    const file = path.join(scratch, "plex-watch.json")
    const script = existsSync(file) ? JSON.parse(readFileSync(file, "utf8")) : {}
    if (script.plexamp) {
      const items = script.ended ? [] : [plexampSession(script)]
      if (script.video) items.push({ ratingKey: "video-1", sessionKey: "40", type: "movie", title: "Proof video", User: { id: 42, title: "Video viewer" }, Session: { id: "proof-video", location: "wan" }, Player: { state: "playing" }, viewOffset: script.offset * 1000 })
      return ok({ MediaContainer: { size: items.length, Metadata: items } })
    }
    const elapsed = (Date.now() - (script.startedAt || Date.now())) / 1000
    const paused = elapsed >= 150 && elapsed < 210
    const playhead = Math.min(300, elapsed < 150 ? elapsed : elapsed < 210 ? 150 : elapsed - 60)
    // reportEvery makes the client report its position only every that many seconds of play, as Plexamp does every 15.
    const position = script.reportEvery ? Math.floor(playhead / script.reportEvery) * script.reportEvery : playhead
    const items = script.startedAt && elapsed >= 0 && elapsed < 360 ? [{
      ratingKey: "track-1", sessionKey: "1", guid: "plex://track/proof", type: "track", title: "Six-minute proof",
      duration: 300000, viewOffset: Math.max(0, position) * 1000,
      User: { id: 42, title: "Shared viewer" }, Session: { id: "proof-stream", location: "wan" },
      Player: { state: paused ? "paused" : "playing", title: "Plexamp", platform: "Android", address: "192.0.2.42" },
    }] : []
    return ok({ MediaContainer: { size: items.length, Metadata: items } })
  }
  if (/^\/plex-watch\/library\/metadata\/(3120|3121|3122|video-1)$/.test(endpoint)) {
    const key = endpoint.split("/").at(-1)
    return ok({ MediaContainer: { Metadata: [{ ratingKey: key, type: key === "video-1" ? "movie" : "track", title: `Proof ${key}` }] } })
  }
  if (endpoint === "/plex-watch/library/metadata/track-1") {
    const script = JSON.parse(readFileSync(path.join(scratch, "plex-watch.json"), "utf8"))
    return ok({ MediaContainer: { Metadata: [{ ratingKey: "track-1", type: "track", title: "Six-minute proof", guid: "plex://track/proof", Guid: [{ id: "mbid://proof-recording" }], lastViewedAt: Math.floor((script.startedAt + 350000) / 1000) }] } })
  }
  if (["/plex-video/status/sessions", "/plex-music/status/sessions"].includes(endpoint)) return ok({ MediaContainer: { size: 0, Metadata: [] } })
  if (endpoint === "/plex-music/identity") return ok({ MediaContainer: { machineIdentifier: "verify-music-machine" } })
  if (endpoint === "/plex-video/library/metadata/10")
    return ok({ MediaContainer: { Metadata: [{ type: "show", ratingKey: "10", guid: "plex://show/severance", Guid: [{ id: "tvdb://371980" }] }] } })
  if (endpoint === "/plex-video/identity") return ok({ MediaContainer: { machineIdentifier: "verify-video-machine" } })
  if (endpoint === "/plex-video/library/sections/movies/all") {
    const item = { ratingKey: "verify-video-key", guid: "plex://movie/verify-video", Guid: [{ id: "tmdb://70001" }] }
    const guid = address.searchParams.get("guid")
    const items = !guid || guid === item.guid ? [item] : []
    return ok({ MediaContainer: { size: items.length, Metadata: items } })
  }
  if (endpoint === "/silo/api/v2/scan") return { status: 202, body: {} }
  if (/^\/(radarr|sonarr)\/api\/v3\/qualityprofile$/.test(endpoint)) return ok([{ id: 4, name: "HD" }])
  if (/^\/(radarr|sonarr)\/api\/v3\/rootfolder$/.test(endpoint)) return ok([{ id: 1, path: `/${endpoint.split("/")[1]}` }])
  if (endpoint === "/lidarr/api/v1/qualityprofile") return ok([{ id: 6, name: "Music" }])
  if (endpoint === "/lidarr/api/v1/rootfolder") return ok([{ id: 1, path: "/music", defaultQualityProfileId: 6 }])
  if (live?.lidarr && endpoint === "/lidarr/api/v1/artist" && !address.searchParams.has("mbId")) return ok(live.lidarr)
  if (live?.calendar && endpoint === "/lidarr/api/v1/calendar") return ok(live.calendar)
  if (["/lidarr/api/v1/calendar", "/lidarr/api/v1/artist", "/lidarr/api/v1/artist/lookup", "/lidarr/api/v1/album/lookup"].includes(endpoint))
    return ok([])
  if (endpoint.endsWith("/api/v3/movie/lookup") || endpoint.endsWith("/api/v3/series/lookup")) return ok([])
  if (endpoint.endsWith("/queue/details")) return ok([])
  if (endpoint.includes("/api/v3/history/since")) return ok([])
  if (endpoint.includes("/api/v3/history")) return ok({ records: [], page: 1, pageSize: 20, totalRecords: 0 })
  if (endpoint.endsWith("/system/status")) return ok({ version: "fixture" })
  if (endpoint === "/radarr/api/v3/movie" && request.method === "GET") return ok(titles("radarr"))
  if (endpoint === "/sonarr/api/v3/series" && request.method === "GET") return ok(titles("sonarr"))
  if (/^\/radarr\/api\/v3\/movie\/\d+$/.test(endpoint))
    return ok(titles("radarr").find(title => String(title.id) === endpoint.split("/").at(-1)) ?? {})
  if (/^\/sonarr\/api\/v3\/series\/\d+$/.test(endpoint))
    return ok(titles("sonarr").find(title => String(title.id) === endpoint.split("/").at(-1)) ?? {})
  if (endpoint === "/sonarr/api/v3/episodefile") {
    const title = manifest.titles.find(
      item => item.kind === "sonarr" && String(item.id) === address.searchParams.get("seriesId")
    )
    return ok(title?.files ?? [])
  }
  if (endpoint === "/sonarr/api/v3/episode") return ok([])
  if (endpoint.startsWith("/discord/api/webhooks/"))
    return request.method === "POST" ? { status: 204 } : ok({ id: "fixture", type: 1 })
  return { status: 404, body: { error: "No verify-curatebrr stub route" }, unexpected: true }
}

const tlsPrefixes = {
  "api.themoviedb.org": "/tmdb",
  "plex.tv": "/plextv",
  "webservice.fanart.tv": "/fanart",
  "assets.fanart.tv": "/assets",
  "coverartarchive.org": "/covers",
  "images.lidarr.audio": "/lidarr-art",
  "musicbrainz.org": "/musicbrainz",
}

async function runUpstream(scratch) {
  const log = path.join(scratch, "upstream-requests.jsonl")
  const handle = (prefix = "") => async (request, response) => {
    const address = new URL(prefix + request.url, "http://upstream")
    const chunks = []
    for await (const chunk of request) chunks.push(chunk)
    const body = Buffer.concat(chunks).toString()
    let answer
    try {
      answer = upstreamResponse(scratch, request, address)
    } catch (error) {
      answer = { status: 500, body: { error: String(error) }, unexpected: true }
    }
    if (address.pathname === "/__verify/ping") {
      response.writeHead(200, { "Content-Type": "application/json" })
      return response.end(JSON.stringify(answer.body))
    }
    appendFileSync(
      log,
      `${JSON.stringify({
        at: new Date().toISOString(),
        method: request.method,
        path: address.pathname,
        query: address.search.replace(/(apikey|api_key)=[^&]*/g, "$1=REDACTED"),
        body: address.pathname.endsWith("/AuthenticateByName") ? "REDACTED" : body,
        status: answer.status,
        unexpected: Boolean(answer.unexpected),
        hasCredential: Boolean(
          address.searchParams.has("apikey") || address.searchParams.has("api_key") || request.headers["x-api-key"] || request.headers["x-plex-token"] || request.headers["x-emby-token"] || request.headers.authorization
        ),
      })}\n`
    )
    if (answer.delayMs) await new Promise(resolve => setTimeout(resolve, answer.delayMs))
    if (answer.body?.fixturePNG) {
      response.writeHead(answer.status, { "Content-Type": "image/png" })
      return response.end(Buffer.from(answer.body.fixturePNG, "base64"))
    }
    response.writeHead(answer.status, { "Content-Type": "application/json" })
    response.end(answer.body === undefined ? "" : JSON.stringify(answer.body))
  }
  const server = http.createServer(handle())
  const listening = listener => new Promise(resolve => listener.listen(0, "127.0.0.1", () => resolve(listener.address().port)))
  const port = await listening(server)
  let proxyPort
  const certificate = path.join(scratch, "tls-cert.pem")
  if (existsSync(certificate)) {
    const tls = https.createServer(
      { key: readFileSync(path.join(scratch, "tls-key.pem")), cert: readFileSync(certificate) },
      (request, response) => handle(tlsPrefixes[(request.headers.host || "").split(":")[0]] || "/tls-unknown")(request, response)
    )
    const tlsPort = await listening(tls)
    const proxy = http.createServer((_request, response) => response.writeHead(502).end())
    proxy.on("connect", (request, client, head) => {
      appendFileSync(path.join(scratch, "connect.log"), request.url + "\n")
      if (!Object.keys(tlsPrefixes).some(host => request.url === host + ":443")) return client.end("HTTP/1.1 403 Forbidden\r\n\r\n")
      const target = net.connect(tlsPort, "127.0.0.1", () => {
        client.write("HTTP/1.1 200 Connection Established\r\n\r\n")
        if (head.length) target.write(head)
        client.pipe(target)
        target.pipe(client)
      })
      target.on("error", () => client.destroy())
      client.on("error", () => target.destroy())
    })
    proxyPort = await listening(proxy)
  }
  writeFileSync(path.join(scratch, "upstream.json"), JSON.stringify({ port, proxyPort }))
  const close = () => server.close(() => process.exit(0))
  process.on("SIGTERM", close)
  process.on("SIGINT", close)
}


function launchServer(instance, executable, log) {
  const out = openSync(log, "a")
  return spawn(executable, ["--config-dir", instance.scratch, "serve"], {
    detached: true,
    stdio: ["ignore", out, out],
    env: { PATH: process.env.PATH, HOME: process.env.HOME, ...instance.launchEnv },
  })
}

async function restart(instance, { tmdb, crash = false } = {}) {
  if (tmdb !== undefined) {
    assert.ok(instance.tmdb, "start with --tmdb to switch the fixture key")
    instance.launchEnv.CURATEBRR__TMDB_API_KEY = tmdb ? "verify-tmdb-key" : ""
  }
  const { app, scratch, localURL } = instance
  assert.ok(owned(app))
  process.kill(app.pid, crash ? "SIGKILL" : "SIGTERM")
  await until(() => !owned(app), "curatebrr did not shut down")
  const child = launchServer(instance, path.join(scratch, "curatebrr"), app.log)
  await once(child, "spawn")
  child.unref()
  instance.app = { ...app, ...claim(child, scratch) }
  writeFileSync(INSTANCE, JSON.stringify(instance, null, 2))
  await until(async () => {
    if (!owned(instance.app)) throw new Error("curatebrr exited on restart")
    try { return (await get(localURL + "/health")).ok } catch { return false }
  }, "curatebrr did not restart")
}

async function start() {
  const existing = readInstance()
  if (existing) {
    if (owned(existing.app))
      fail(`an instance is already running for this checkout at ${existing.origin}; drive it or run \`verify.mjs stop\``)
    console.log("verify: an earlier instance is gone; stopping what survives, archiving its logs, removing its scratch")
    await stop({ quiet: true })
  }
  if (process.platform !== "linux") fail("the helper reads /proc and ss; run it on Linux")
  const seeded = !flag("--empty")
  const previous = option("--upgrade-from")
  if (previous && (seeded || flag("--swizzin"))) fail("--upgrade-from needs --empty without a proxy")
  if (!flag("--no-build")) {
    console.log("verify: make build (frontend + Go binary)")
    execFileSync("make", ["build"], { cwd: ROOT, stdio: ["ignore", "inherit", "inherit"] })
  }
  const built = option("--binary") || path.join(ROOT, "bin/curatebrr")
  if (!existsSync(built)) fail("bin/curatebrr is missing; run without --no-build")
  const runId = `${stamp()}-${git("rev-parse", "--short", "HEAD")}`
  const evidence = path.join(STATE_DIR, runId)
  await mkdir(evidence, { recursive: true })
  const tmdb = flag("--tmdb")
  const plexTV = flag("--plex-tv")
  const tls = tmdb || plexTV
  const scratch = execFileSync("bash", [".github/scripts/test-scratch.sh", "verify"], { cwd: ROOT, encoding: "utf8" }).trim()
    || await mkdtemp(path.join(tmpdir(), "curatebrr-verify-"))
  const instance = { runId, scratch, evidence, seeded, tmdb, plexTV }
  try {
    writeFileSync(INSTANCE, JSON.stringify(instance, null, 2))
    const binary = path.join(scratch, "curatebrr")
    await copyFile(built, binary)
    execFileSync("chmod", ["+x", binary])
    Object.assign(instance, {
      ...buildRevision(binary),
      checkoutHead: git("rev-parse", "HEAD"),
      binarySha256: sha256(binary),
      startedAt: new Date().toISOString(),
      credentials: OWNER,
    })
    if (tls)
      execFileSync("openssl", [
        "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-subj", "/CN=curatebrr-verify",
        "-keyout", path.join(scratch, "tls-key.pem"), "-out", path.join(scratch, "tls-cert.pem"),
        "-addext", "subjectAltName=" + Object.keys(tlsPrefixes).map(host => "DNS:" + host).join(","), "-addext", "basicConstraints=critical,CA:TRUE",
      ], { stdio: "ignore" })
    const upstream = spawn(process.execPath, [SCRIPT, "upstream", scratch], { detached: true, stdio: "ignore" })
    await once(upstream, "spawn")
    upstream.unref()
    instance.upstream = claim(upstream, scratch)
    writeFileSync(INSTANCE, JSON.stringify(instance, null, 2))
    await until(() => existsSync(path.join(scratch, "upstream.json")), "upstream stub did not listen", WAIT_MS)
    const listening = JSON.parse(readFileSync(path.join(scratch, "upstream.json")))
    instance.upstream.origin = `http://127.0.0.1:${listening.port}`
    writeFileSync(INSTANCE, JSON.stringify(instance, null, 2))
    if (seeded) {
      console.log("verify: seeding through web/e2e TestUIFixture (seed mode)")
      execFileSync("go", ["test", "./web/e2e", "-run", "^TestUIFixture$", "-count=1"], {
        cwd: ROOT,
        stdio: ["ignore", "inherit", "inherit"],
        env: {
          ...process.env,
          CGO_ENABLED: "0",
          CURATEBRR_UI_FIXTURE: JSON.stringify({ directory: scratch, upstream: instance.upstream.origin, mode: "seed" }),
        },
        timeout: 180_000,
      })
    }
    if (flag("--play-libraries")) {
      execFileSync(process.execPath, [SCRIPT, "fixture", "play-libraries"], { stdio: "inherit" })
      await writeFile(path.join(scratch, "routes.json"), JSON.stringify({
        "GET /plex-watch/library/sections": { status: 200, body: { MediaContainer: { Directory: [{ key: "7", title: "Music", type: "artist" }] } } },
        "GET /plex-watch/library/metadata/10,99": { status: 200, body: { MediaContainer: { Metadata: [{ ratingKey: "10", librarySectionID: 7, librarySectionTitle: "Old name" }] } } },
      }))
    }
    if (flag("--anchor")) await writeFile(path.join(scratch, "anchor"), "verify-curatebrr storage anchor\n")
    await writeFile(path.join(scratch, "watch-history.json"), JSON.stringify({ count: Number(option("--watch-history") || 0) }))
    const port = await freePort()
    instance.prefix = (option("--base-url") || "").replace(/\/$/, "")
    if (flag("--swizzin") && !instance.prefix) throw new Error("--swizzin requires --base-url /curatebrr/")
    instance.origin = `http://127.0.0.1:${port}`
    instance.publicOrigin = flag("--swizzin") ? `https://127.0.0.1:${await freePort()}` : instance.origin
    instance.localURL = instance.origin + instance.prefix
    // Pick a zone where it is about noon so the 23:59 daily compare cannot fire mid-run.
    const offset = new Date().getUTCHours() - 12
    const zone = offset === 0 ? "Etc/GMT" : `Etc/GMT${offset > 0 ? "+" : ""}${offset}`
    const log = path.join(scratch, "app.log")
    instance.launchEnv = {
      CURATEBRR__HOST: "127.0.0.1",
      CURATEBRR__PORT: String(port),
      // Proofs read routine debug lines, such as each watch poll.
      CURATEBRR__LOG_LEVEL: "DEBUG",
      CURATEBRR__PUBLIC_URL: instance.publicOrigin,
      CURATEBRR__BASE_URL: instance.prefix || "/",
      CURATEBRR__SECURE_COOKIE: String(flag("--swizzin")),
      ...(flag("--anchor") ? { CURATEBRR__ANCHOR_PATH: path.join(scratch, "anchor") } : {}),
      CURATEBRR__ARR_POLL_INTERVAL: "24h",
      CURATEBRR__WATCH_POLL_INTERVAL: option("--watch-interval") || "24h",
      CURATEBRR__WATCH_PLEX_POLL_INTERVAL: option("--plex-interval") || "10s",
      CURATEBRR__PASS_INTERVAL: option("--pass-interval") || "24h",
      CURATEBRR__REFRESH_QUIET_PERIOD: option("--quiet-period") || "2m",
      CURATEBRR__COMPARE_TIME: "23:59",
      CURATEBRR__TIME_ZONE: zone,
      ...(flag("--bundled-keys") ? {} : { CURATEBRR__TMDB_API_KEY: tmdb ? "verify-tmdb-key" : "" }),
      HTTPS_PROXY: tls ? `http://127.0.0.1:${listening.proxyPort}` : "http://127.0.0.1:9",
      HTTP_PROXY: "http://127.0.0.1:9",
      NO_PROXY: "127.0.0.1,localhost",
      ...(tls ? { SSL_CERT_FILE: path.join(scratch, "tls-cert.pem") } : {}),
    }
    const launch = executable => launchServer(instance, executable, log)
    if (previous) {
      const old = launch(path.resolve(previous))
      await once(old, "spawn")
      instance.app = { ...claim(old, scratch), port, log }
      instance.upgradeFrom = buildRevision(previous)
      writeFileSync(INSTANCE, JSON.stringify({ ...instance, ...instance.upgradeFrom, binarySha256: sha256(previous) }, null, 2))
      await until(async () => {
        if (!owned(instance.app)) throw new Error("previous binary exited")
        try { return (await usable(instance)).ok } catch { return false }
      }, "previous binary did not reach setup")
      execFileSync(process.execPath, [SCRIPT, "drive", "groups-setup"], { stdio: "inherit" })
      const stopped = once(old, "exit")
      old.kill("SIGTERM")
      await stopped
      instance.seeded = true
    }
    const app = launch(binary)
    await once(app, "spawn")
    app.unref()
    instance.app = { ...claim(app, scratch), port, log }
    writeFileSync(INSTANCE, JSON.stringify(instance, null, 2))
    await until(async () => {
      if (!owned(instance.app)) throw new Error(`curatebrr exited; see ${log}`)
      try {
        return (await (await get(`${instance.localURL}/health`)).json()).status === "ok"
      } catch {
        return false
      }
    }, "curatebrr did not answer /health")
    await until(async () => (await usable(instance)).ok, "curatebrr answered /health but sign-in state is not usable")
    if (flag("--swizzin")) {
      instance.proxy = claim(await startProxy(instance), scratch)
      writeFileSync(INSTANCE, JSON.stringify(instance, null, 2))
      await until(() => owned(instance.proxy) && execFileSync("ss", ["-Hltnp", `sport = :${new URL(instance.publicOrigin).port}`],
        { encoding: "utf8" }).includes(`pid=${instance.proxy.pid},`), "nginx did not bind its port")
    }
    console.log(
      JSON.stringify({ origin: instance.origin, seeded, evidence, scratch, owner: OWNER.username }, null, 2)
    )
    console.log(`READY ${instance.publicOrigin}${instance.prefix}/`)
  } catch (error) {
    console.error(`verify: start failed: ${error.message}`)
    await stop({ quiet: true, instance })
    process.exit(1)
  }
}

async function freePort() {
  const server = http.createServer()
  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve))
  const { port } = server.address()
  await new Promise(resolve => server.close(resolve))
  return port
}

async function usable(instance) {
  const status = await (await get(`${instance.localURL}/auth/status`)).json()
  if (!instance.seeded) return { ok: status.setupRequired === true, detail: "first-run setup required" }
  const signIn = await get(`${instance.localURL}/auth/sign-in`, {
    method: "POST",
    headers: { "Content-Type": "application/json", Origin: instance.publicOrigin },
    body: JSON.stringify(OWNER),
  })
  return { ok: !status.setupRequired && signIn.status === 200, detail: `sign-in HTTP ${signIn.status}` }
}


async function doctor() {
  const instance = requireInstance()
  const results = []
  const check = async (name, operation) => {
    try {
      const detail = await operation()
      results.push({ name, ok: true, detail })
    } catch (error) {
      results.push({ name, ok: false, detail: error.message })
    }
  }
  await check("app process", () => {
    assert.ok(owned(instance.app), `pid ${instance.app?.pid} is not the curatebrr this start launched`)
    return `pid ${instance.app.pid}`
  })
  await check("upstream stub process", () => {
    assert.ok(owned(instance.upstream), `pid ${instance.upstream?.pid} is not the stub this start launched`)
    return `pid ${instance.upstream.pid} ${instance.upstream.origin}`
  })
  await check("port owned by our process", () => {
    const listeners = execFileSync("ss", ["-Hltnp", `sport = :${instance.app.port}`], { encoding: "utf8" })
    assert.match(listeners, new RegExp(`pid=${instance.app.pid},`), `port ${instance.app.port} is not held by our pid`)
    return `127.0.0.1:${instance.app.port}`
  })
  if (instance.proxy) await check("nginx process", () => {
    assert.ok(owned(instance.proxy), "the proxy this start launched is no longer running")
    return instance.publicOrigin
  })
  await check("health", async () => {
    const body = await (await get(`${instance.localURL}/health`)).json()
    assert.equal(body.status, "ok")
    execFileSync(path.join(instance.scratch, "curatebrr"), ["--config-dir", instance.scratch, "healthcheck"], {
      env: { CURATEBRR__PORT: String(instance.app.port), CURATEBRR__BASE_URL: instance.prefix },
    })
    return `version ${body.version}, CLI passed`
  })
  await check("build matches checkout", () => {
    const head = git("rev-parse", "HEAD")
    const built = option("--binary") || path.join(ROOT, "bin/curatebrr")
    if (head !== instance.revision)
      throw new Error(`binary was built from ${instance.revision.slice(0, 7)} but HEAD is ${head.slice(0, 7)}; run \`stop\` then \`start\` (with a build)`)
    if (existsSync(built) && sha256(built) !== instance.binarySha256)
      throw new Error("bin/curatebrr was rebuilt since start; restart to test the new build")
    return `binary built from ${instance.revision.slice(0, 7)}${instance.dirty ? " with uncommitted changes" : ""}`
  })
  await check("setup state", async () => {
    const status = await (await get(`${instance.localURL}/auth/status`)).json()
    assert.equal(typeof status.setupRequired, "boolean")
    if (instance.seeded) assert.equal(status.setupRequired, false, "setup reopened on a seeded instance")
    return status.setupRequired ? "first-run setup required" : "first-run setup closed"
  })
  await check("upstream stub answers", async () => {
    assert.equal((await get(`${instance.upstream.origin}/__verify/ping`)).status, 200)
    return "ping 200"
  })
  await check("no unexpected upstream calls", () => {
    const unexpected = upstreamRequests(instance).filter(request => request.unexpected)
    if (unexpected.length)
      throw new Error(unexpected.map(request => `${request.method} ${request.path}`).slice(0, 5).join(", "))
    return "none"
  })
  for (const result of results) console.log(`${result.ok ? "OK  " : "FAIL"} ${result.name}: ${result.detail}`)
  console.log(`origin ${instance.origin}  evidence ${instance.evidence}`)
  process.exit(results.every(result => result.ok) ? 0 : 1)
}

function upstreamRequests(instance) {
  const file = path.join(instance.scratch, "upstream-requests.jsonl")
  if (!existsSync(file)) return []
  return readFileSync(file, "utf8")
    .split("\n")
    .filter(Boolean)
    .map(line => JSON.parse(line))
}


function fixture() {
  const instance = requireInstance()
  const [mode, folder = ""] = args
  if (!["quiet-held", "libraries", "recent-tv", "managed-title", "managed-title-cleanup", "digest-native-links", "missed-refresh", "album-import", "token-rotation", "plex-watch", "play-libraries", "tautulli", "title-watch", "watching", "people"].includes(mode))
    fail("usage: fixture quiet-held <folder> | libraries [empty] | recent-tv | managed-title | managed-title-cleanup | digest-native-links | missed-refresh | album-import | token-rotation | plex-watch | play-libraries | tautulli | title-watch | watching | people")
  if (!instance.seeded) fail("fixture modes build on the seed; start without --empty")
  execFileSync("go", ["test", "./web/e2e", "-run", "^TestUIFixture$", "-count=1"], {
    cwd: ROOT,
    stdio: ["ignore", "inherit", "inherit"],
    env: {
      ...process.env,
      CGO_ENABLED: "0",
      CURATEBRR_UI_FIXTURE: JSON.stringify({ directory: instance.scratch, upstream: instance.upstream.origin, mode, folder }),
    },
    timeout: 180_000,
  })
  // curatebrr caches Lidarr's artist names for ten minutes from its first read, and drive's Home
  // landing reads them before a journey gets control. So the Lidarr library the fixture's track
  // plays name has to answer from now on, or tracks stay unlinked for the whole run.
  if (mode === "watching") {
    const file = path.join(instance.scratch, "streams.json")
    const scripted = existsSync(file) ? JSON.parse(readFileSync(file, "utf8")) : { plex: [], silo: [] }
    scripted.lidarr ??= [{ artistName: "Radiohead", foreignArtistId: "a74b1b7f-71a5-4011-9441-d0b5e4122711" }]
    writeFileSync(file, JSON.stringify(scripted))
  }
}


function route() {
  const instance = requireInstance()
  const file = path.join(instance.scratch, "routes.json")
  const routes = existsSync(file) ? JSON.parse(readFileSync(file, "utf8")) : {}
  if (flag("--clear")) {
    writeFileSync(file, "{}")
    return console.log("routes cleared")
  }
  if (flag("--list")) return console.log(JSON.stringify(routes, null, 2))
  const [key, status, body] = args
  if (!key || !/^[A-Z]+ \//.test(key) || !status) fail('usage: route "METHOD /path[*]" <status> [json-body]')
  routes[key] = { status: Number(status), ...(body ? { body: JSON.parse(body) } : {}) }
  writeFileSync(file, JSON.stringify(routes, null, 2))
  console.log(`${key} -> ${status}`)
}


async function drive() {
  const instance = requireInstance()
  const appURL = instance.publicOrigin + instance.prefix
  const journeyArg = args.find(arg => !arg.startsWith("--"))
  if (!journeyArg) fail("usage: drive <journey.mjs | name in journeys/>")
  const journeyFile = existsSync(journeyArg)
    ? path.resolve(journeyArg)
    : path.join(SKILL, "journeys", journeyArg.endsWith(".mjs") ? journeyArg : `${journeyArg}.mjs`)
  if (!existsSync(journeyFile)) fail(`journey not found: ${journeyArg}`)
  const name = path.basename(journeyFile, ".mjs")
  const evidence = path.join(instance.evidence, `${stamp()}-${name}`)
  mkdirSync(evidence, { recursive: true })
  const playwrightModule = process.env.PLAYWRIGHT_MODULE || PLAYWRIGHT_DEFAULT
  if (!existsSync(path.join(playwrightModule, "index.mjs")))
    fail(`Playwright not found at ${playwrightModule}; see SKILL.md Launch step 1`)
  const { chromium } = await import(pathToFileURL(path.join(playwrightModule, "index.mjs")).href)
  const report = {
    journey: name,
    revision: instance.revision,
    dirty: instance.dirty,
    origin: instance.publicOrigin,
    appURL,
    binarySha256: instance.binarySha256,
    startedAt: new Date().toISOString(),
    captures: [],
    warnings: [],
    browserErrors: [],
  }
  const upstreamBefore = upstreamRequests(instance).length
  const browser = await chromium.launch({ headless: true })
  let page
  try {
    const context = await browser.newContext({
      viewport: { width: 390, height: 844 }, colorScheme: "dark",
      ...(instance.proxy ? { ignoreHTTPSErrors: true, httpCredentials: { ...proxyAuth, origin: instance.publicOrigin } } : {}),
    })
    context.setDefaultTimeout(WAIT_MS)
    // Poster hosts answer in the browser with a flat SVG, its tone picked from the image path so
    // different titles look different. Nothing reaches TMDB or TVDB.
    const tones = ["#2a4a6b", "#6b3a2a", "#2a6b4f", "#5a2a6b", "#6b5f2a"]
    const poster = routeRequest => {
      const name = new URL(routeRequest.request().url()).pathname
      const fill = tones[Array.from(name).reduce((sum, char) => sum + char.charCodeAt(0), 0) % tones.length]
      return routeRequest.fulfill({
        contentType: "image/svg+xml",
        body: `<svg xmlns="http://www.w3.org/2000/svg" width="342" height="513"><path fill="${fill}" d="M0 0h342v513H0z"/></svg>`,
      })
    }
    await context.route("https://image.tmdb.org/**", poster)
    await context.route("https://artworks.thetvdb.com/**", poster)
    page = await context.newPage()
    page.on("pageerror", error => report.browserErrors.push(error.message))
    const capture = async (label, expected, locator, mask = []) => {
      const file = path.join(evidence, `${String(report.captures.length + 1).padStart(2, "0")}-${label}.png`)
      await (locator ? locator.screenshot({ path: file, mask }) : page.screenshot({ path: file, fullPage: true, mask }))
      const shown = locator ? locator.page() : page
      const viewport = shown.viewportSize()
      const overflow = await shown.evaluate(() => document.documentElement.scrollWidth > innerWidth)
      if (overflow) report.warnings.push(`${label}: horizontal overflow at ${viewport.width}px`)
      report.captures.push({ file: path.relative(ROOT, file), viewport, expected })
    }
    const navigate = async label => {
      const phone = page.viewportSize().width < 651
      const tabs = page.getByRole("navigation", { name: "Primary" })
      const tab = tabs.getByRole("link", { name: label, exact: true })
      const primary = phone && (await tab.count()) > 0
      if (phone && !primary) await tabs.getByRole("button", { name: /^More(?:, needs attention)?$/ }).click()
      await (primary ? tabs : page.getByRole("navigation", { name: "Workspace navigation" }))
        .getByRole("link", { name: new RegExp(`^${label}(?:, \\d+ (?:open|held)|, \\d+ streams? now|, stream count unknown)?$`) })
        .click()
      await page.getByRole("heading", { name: label, exact: true }).waitFor()
      await page.getByText("Loading...", { exact: true }).first().waitFor({ state: "hidden" })
    }
    const api = async (method, address, data) => {
      const response = await context.request.fetch(`${appURL}${address}`, {
        method,
        ...(data === undefined ? {} : { data }),
        headers: { Origin: instance.publicOrigin },
      })
      const text = await response.text()
      let json
      try {
        json = text ? JSON.parse(text) : undefined
      } catch {
        json = undefined
      }
      return { status: response.status(), json, text }
    }
    const upstream = {
      origin: instance.upstream.origin,
      requests: () => upstreamRequests(instance).slice(upstreamBefore),
      route: (key, status, body) => {
        execFileSync(process.execPath, [SCRIPT, "route", key, String(status), ...(body === undefined ? [] : [JSON.stringify(body)])])
      },
      clearRoutes: () => execFileSync(process.execPath, [SCRIPT, "route", "--clear"]),
    }
    await page.goto(appURL + "/", { waitUntil: "domcontentloaded" })
    if (!instance.seeded && (await (await get(`${instance.localURL}/auth/status`)).json()).setupRequired) {
      await page.getByRole("heading", { name: "Create owner account", exact: true }).waitFor()
      await capture("setup", "First-run owner setup screen")
      await page.getByLabel("Username", { exact: true }).fill(OWNER.username)
      await page.getByLabel("Password", { exact: true }).fill(OWNER.password)
      const confirm = page.getByLabel("Confirm password", { exact: true })
      if (await confirm.count()) await confirm.fill(OWNER.password)
      await page.getByRole("button", { name: "Create owner account", exact: true }).click()
    } else {
      await page.getByRole("heading", { name: "Sign in", exact: true }).waitFor()
      await page.getByLabel("Username", { exact: true }).fill(OWNER.username)
      await page.getByLabel("Password", { exact: true }).fill(OWNER.password)
      await page.getByRole("button", { name: "Sign in", exact: true }).click()
    }
    await page.getByRole("heading", { level: 1, name: /^(Home|What should curatebrr do\?|Connections|Playing|Activity|Discover|Search)$/ }).first().waitFor()
    const journey = (await import(pathToFileURL(journeyFile).href)).default
    await journey({ restart: options => restart(instance, options), page, context, origin: instance.publicOrigin, appURL, localURL: instance.localURL, capture, navigate, api, upstream, assert, wait, until })
    report.status = "PASSED"
  } catch (error) {
    report.status = "FAILED"
    report.error = error.stack || String(error)
    if (page && !page.isClosed()) {
      try {
        await page.screenshot({ path: path.join(evidence, "failure.png"), fullPage: true })
        writeFileSync(path.join(evidence, "failure-dom.html"), await page.content())
      } catch {
        // Keep the original failure.
      }
    }
  } finally {
    await browser.close()
    report.finishedAt = new Date().toISOString()
    report.upstreamRequests = upstreamRequests(instance).slice(upstreamBefore)
    if (report.upstreamRequests.some(request => request.unexpected))
      report.warnings.push("Unexpected upstream calls; see upstreamRequests[].unexpected")
    writeFileSync(path.join(evidence, "report.json"), JSON.stringify(report, null, 2))
  }
  for (const capture of report.captures) console.log(`capture ${capture.file}  (${capture.expected})`)
  for (const warning of report.warnings) console.log(`WARN ${warning}`)
  for (const error of report.browserErrors) console.log(`BROWSER ERROR ${error}`)
  console.log(`${report.status} ${name}  report ${path.relative(ROOT, path.join(evidence, "report.json"))}`)
  if (report.status !== "PASSED") {
    console.error(report.error)
    process.exit(1)
  }
}


async function stop({ quiet = false, instance = readInstance() } = {}) {
  if (!instance) {
    if (!quiet) console.log("verify: no instance recorded for this checkout")
    return
  }
  for (const [label, entry] of [
    ["nginx", instance.proxy],
    ["curatebrr", instance.app],
    ["upstream stub", instance.upstream],
  ]) {
    if (!owned(entry)) continue
    process.kill(entry.pid, "SIGTERM")
    try {
      await until(() => !owned(entry), `${label} ignored SIGTERM`, 5_000)
    } catch {
      if (owned(entry)) process.kill(entry.pid, "SIGKILL")
    }
    console.log(`stopped ${label} pid ${entry.pid}`)
  }
  if (instance.evidence && existsSync(instance.scratch)) {
    mkdirSync(instance.evidence, { recursive: true })
    for (const file of ["app.log", "upstream-requests.jsonl"]) {
      const source = path.join(instance.scratch, file)
      if (existsSync(source)) {
        const text = (await readFile(source, "utf8")).replaceAll(OWNER.password, "[REDACTED]")
        writeFileSync(path.join(instance.evidence, file), text)
      }
    }
  }
  if (instance.scratch) await rm(instance.scratch, { recursive: true, force: true })
  await rm(INSTANCE, { force: true })
  console.log(`evidence kept at ${path.relative(ROOT, instance.evidence)}`)
}

switch (command) {
  case "upstream":
    await runUpstream(args[0])
    break
  case "start":
    await start()
    break
  case "doctor":
    await doctor()
    break
  case "drive":
    await drive()
    break
  case "fixture":
    fixture()
    break
  case "route":
    route()
    break
  case "requests":
    console.log(JSON.stringify(upstreamRequests(requireInstance()), null, 2))
    break
  case "stop":
    await stop()
    break
  default:
    fail("commands: start [--empty] [--anchor] [--no-build] [--tmdb] [--plex-tv] | doctor | drive <journey> | fixture <mode> | route | requests | stop")
}
