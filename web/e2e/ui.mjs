// SPDX-License-Identifier: GPL-2.0-or-later

import assert from "node:assert/strict"
import { monitorArtistFromAlbumCard, presentTMDBAttribution, retainRequestConnection } from "./discovery.mjs"
import { completeRequestJourneys } from "./workspace.mjs"
import { writeFileSync } from "node:fs"
import { execFile, spawn } from "node:child_process"
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises"
import http from "node:http"
import https from "node:https"
import net from "node:net"
import { tmpdir } from "node:os"
import path from "node:path"
import { promisify } from "node:util"
import { pathToFileURL } from "node:url"

// These limits bound the isolated acceptance runner, not product behavior.
const WAIT_MS = 8_000
const FIXTURE_MS = 60_000
const SCRIPT_MS = 180_000
const CLEANUP_MS = 5_000
const startedAt = Date.now()
const phases = []
let currentPhase = "bootstrap"
let failedPhase = null
let stopping = false
let deadlineExceeded = false
let secretResultPending = false
let evidenceReady = false
let browserProcess
let forceExitTimer
const children = new Set()
const ownedPages = new Map()
const execute = promisify(execFile)
const { chromium } = await bounded(
  "bootstrap: load Playwright",
  () => import(pathToFileURL(path.join(process.env.PLAYWRIGHT_MODULE, "index.mjs")).href)
)
const directory = await bounded("bootstrap: create scratch directory", () =>
  mkdtemp(path.join(tmpdir(), "curatebrr-ui-"))
)
const evidence = path.resolve(".evidence/ui")
await bounded("bootstrap: create evidence directory", () => mkdir(evidence, { recursive: true }))
evidenceReady = true
const username = "owner"
const password = "test-only-owner-password"
const requests = []
const failures = []
const checks = []
const captures = []
const requestSubmissions = []
const secretValues = [password]
let server
let browser
let context
let page
let upstream
let oauth
let proxy
let appLog = ""
let manifest = { titles: [] }
let plexClaimed = false
let plexExpired = false
let scanStatus = 202
let scanDelay = 0
let libraryGate
let profileMode = "ok"
let failedArr
let upstreamOrigin
let origin
const requestedMovies = new Map()
const collectionMovies = new Map([
  [81002, { id: 81002, tmdbId: 81002, title: "The Empire Strikes Back", hasFile: true }],
])
const collectionParts = [
  { id: 81001, title: "Star Wars", release_date: "1977-05-25", poster_path: "/moon.svg" },
  { id: 81002, title: "The Empire Strikes Back", release_date: "1980-05-21", poster_path: "/moon.svg" },
  { id: 81003, title: "Return of the Jedi", release_date: "1983-05-25", poster_path: "/moon.svg" },
]
let collectionJourney = false
let collectionMonitored = false
let collectionUnavailable = false
let movieLookupMode = "ok"
let tmdbConfigured = false
let calendarVariant = "off"
let calendarArtist = {}
let artistVariant = "off"
const tmdbKey = "fixture-application-tmdb-key"
secretValues.push(tmdbKey)
let requestedSeries
const seriesLookup = {
  id: 0,
  tvdbId: 1234,
  title: "Signal lost",
  titleSlug: "signal-lost",
  year: 2024,
  overview: "A remote research crew follows a signal that should not exist.",
  seriesType: "standard",
  monitored: false,
  monitorNewItems: "none",
  qualityProfileId: 0,
  rootFolderPath: "",
  seasons: [0, 1, 2, 3].map(seasonNumber => ({ seasonNumber, monitored: false })),
}
const seriesEpisodes = [
  { id: 101, seriesId: 31, seasonNumber: 1, hasFile: true, monitored: false },
  { id: 201, seriesId: 31, seasonNumber: 2, hasFile: false, monitored: false },
  { id: 202, seriesId: 31, seasonNumber: 2, hasFile: false, monitored: false },
  { id: 203, seriesId: 31, seasonNumber: 2, hasFile: true, monitored: false },
  { id: 301, seriesId: 31, seasonNumber: 3, hasFile: false, monitored: false },
]
const sockets = new Set()

function phase(name) {
  currentPhase = name
  const entry = { elapsedMs: Date.now() - startedAt, name }
  phases.push(entry)
  console.log(`PHASE +${entry.elapsedMs}ms ${name}`)
  if (evidenceReady)
    writeFileSync(
      path.join(evidence, "progress.json"),
      JSON.stringify(
        {
          revision: process.env.CURATEBRR_TEST_REVISION || process.env.GITHUB_SHA || "working-tree",
          currentPhase,
          phases,
          checks,
          captures,
        },
        null,
        2
      )
    )
}
async function bounded(name, operation, timeout = WAIT_MS) {
  let timer
  try {
    return await Promise.race([
      Promise.resolve().then(operation),
      new Promise((_, reject) => {
        timer = setTimeout(() => reject(new Error(`${name} exceeded ${timeout}ms during ${currentPhase}`)), timeout)
      }),
    ])
  } finally {
    clearTimeout(timer)
  }
}
function step(name, operation, timeout = WAIT_MS) {
  if (stopping) return Promise.reject(new Error(`Runner stopped before ${name}`))
  phase(name)
  return bounded(name, operation, timeout)
}
const wait = ms => new Promise(resolve => setTimeout(resolve, ms))
async function until(predicate, message) {
  phase(`wait: ${message}`)
  const deadline = Date.now() + WAIT_MS
  while (Date.now() < deadline) {
    if (stopping) throw new Error(`Runner stopped during ${message}`)
    if (await bounded(message, predicate, Math.max(1, deadline - Date.now()))) return
    await wait(50)
  }
  throw new Error(`${message} exceeded ${WAIT_MS}ms`)
}
function redact(value) {
  return secretValues.reduce((text, secret) => (secret ? text.replaceAll(secret, "[REDACTED]") : text), value)
}
function passed(name) {
  checks.push({ name, result: "PASSED" })
  console.log(`PASS: ${name}`)
}
async function command(name, executable, args, options = {}, timeout = WAIT_MS) {
  phase(name)
  const pending = execute(executable, args, { ...options, timeout, killSignal: "SIGKILL" })
  const child = pending.child
  if (child) children.add(child)
  try {
    return await bounded(name, () => pending, timeout)
  } finally {
    if (child?.exitCode === null) child.kill("SIGKILL")
    children.delete(child)
  }
}
async function listen(service) {
  await step(
    "fixture: bind loopback listener",
    () =>
      new Promise((resolve, reject) => {
        service.once("error", reject)
        service.listen(0, "127.0.0.1", resolve)
      })
  )
  service.on("connection", socket => {
    sockets.add(socket)
    socket.on("close", () => sockets.delete(socket))
  })
  return service.address().port
}
async function unusedPort() {
  const listener = net.createServer()
  const port = await listen(listener)
  await step("fixture: release reserved app port", () => new Promise(resolve => listener.close(resolve)))
  return port
}
async function newPage(name) {
  const tab = await step(`${name}: create page`, () => context.newPage())
  ownedPages.set(tab, name)
  tab.setDefaultTimeout(WAIT_MS)
  tab.setDefaultNavigationTimeout(WAIT_MS)
  tab.on("close", () => ownedPages.delete(tab))
  return tab
}
async function closePage(tab, name) {
  await step(`${name}: close page`, () => tab.close())
}
async function api(method, address) {
  phase(`api: ${method.toUpperCase()} ${new URL(address).pathname}`)
  return bounded("app API request", () => context.request[method](address, { timeout: WAIT_MS }))
}
async function readAPIJSON(response) {
  if (typeof response.finished === "function")
    throw new Error("Read persisted state or the user clipboard instead of a captured browser response body")
  return bounded("read API response JSON", () => response.json())
}
async function apiJSON(address) {
  return readAPIJSON(await api("get", address))
}
async function content() {
  return bounded("read page content", () => page.content())
}
async function fetchWithTimeout(address, options = {}) {
  return bounded(`fetch ${new URL(address).pathname}`, () =>
    fetch(address, { ...options, signal: AbortSignal.timeout(WAIT_MS) })
  )
}
function respond(response, status, value) {
  response.writeHead(status, { "Content-Type": "application/json" })
  response.end(value === undefined ? "" : JSON.stringify(value))
}
function outboundCount(predicate) {
  return requests.filter(predicate).length
}
function scans() {
  return requests.filter(request => request.path === "/silo/api/v2/scan")
}
async function fixture(mode, folder = "") {
  await command(
    `fixture: ${mode}`,
    "go",
    ["test", "./web/e2e", "-run", "^TestUIFixture$", "-count=1"],
    {
      env: {
        ...process.env,
        CURATEBRR_UI_FIXTURE: JSON.stringify({ directory, upstream: upstreamOrigin, mode, folder }),
      },
      maxBuffer: 4 * 1024 * 1024,
    },
    FIXTURE_MS
  )
}
function movies(kind) {
  return manifest.titles
    .filter(title => title.kind === kind)
    .map(title => ({
      id: title.id,
      title: title.title,
      path: title.path,
      hasFile: title.files?.length > 0,
      ...(title.files?.length ? { movieFile: title.files[0] } : {}),
    }))
}
async function createUpstreams() {
  phase("fixture: start declared upstream HTTP endpoints")
  upstream = http.createServer(async (request, response) => {
    request.setTimeout(WAIT_MS, () => request.destroy())
    const address = new URL(request.url, "http://fixture")
    const chunks = []
    for await (const chunk of request) chunks.push(chunk)
    const body = Buffer.concat(chunks).toString()
    requests.push({
      method: request.method,
      path: address.pathname,
      query: address.search,
      body,
      apiKey: request.headers["x-api-key"],
      plexToken: request.headers["x-plex-token"],
      authorization: request.headers.authorization,
      profileId: request.headers["x-profile-id"],
    })
    const movieConnection = address.pathname.startsWith("/radarr-second/") ? "second" : "first"
    const endpoint = address.pathname.replace(/^\/radarr-second\//, "/radarr/")
    const artistID = "22222222-2222-4222-8222-222222222222"
    const albumID = "33333333-3333-4333-8333-333333333333"
    const journeyArtist = {
      id: 7,
      foreignArtistId: artistID,
      artistName: "Known artist",
      monitored: true,
      statistics: { albumCount: 1, totalTrackCount: 2 },
    }
    const journeyAlbum = {
      id: 9,
      foreignAlbumId: albumID,
      title: "Tomorrow",
      artist: journeyArtist,
      statistics: { totalTrackCount: 2 },
    }
    if (endpoint === "/lidarr/api/v1/artist/lookup")
      return respond(response, 200, artistVariant === "off" ? [] : [journeyArtist])
    if (endpoint === "/lidarr/api/v1/artist" && request.method === "GET" && calendarVariant === "off")
      return respond(
        response,
        200,
        artistVariant !== "off" && address.searchParams.get("mbId") === artistID ? [journeyArtist] : []
      )
    if (endpoint === "/lidarr/api/v1/album/lookup") return respond(response, 200, [journeyAlbum])
    if (artistVariant !== "off") {
      if (endpoint === "/lidarr/api/v1/album") return respond(response, 200, [journeyAlbum])
      if (endpoint === "/lidarr/api/v1/track") return respond(response, 200, [])
      if (endpoint === "/lidarr/api/v1/qualityprofile") return respond(response, 200, [{ id: 6, name: "Music" }])
      if (endpoint === "/lidarr/api/v1/rootfolder")
        return respond(response, 200, [{ id: 1, path: "/music", defaultQualityProfileId: 6 }])
      if (endpoint.startsWith("/plex-down/")) {
        if (artistVariant === "Unknown") return respond(response, 503, { error: "Music server unavailable" })
        const metadata = endpoint.endsWith("/all")
          ? artistVariant === "Not in library"
            ? []
            : [
                {
                  type: "artist",
                  ratingKey: "fresh-artist",
                  title: "Known artist",
                  Guid: [{ id: `musicbrainz://${artistID}` }],
                },
              ]
          : endpoint.includes("fresh-artist")
            ? [
                {
                  type: "album",
                  ratingKey: "fresh-album",
                  title: "Tomorrow",
                  Guid: [{ id: `musicbrainz://${albumID}` }],
                },
              ]
            : [1, 2].slice(0, artistVariant === "Partially in library" ? 1 : 2).map(id => ({
                type: "track",
                ratingKey: `track-${id}`,
                index: id,
                parentIndex: 1,
                Guid: [{ id: `musicbrainz://44444444-4444-4444-8444-44444444444${id}` }],
              }))
        return respond(response, 200, {
          MediaContainer: {
            machineIdentifier: "current-music-server",
            size: metadata.length,
            offset: 0,
            totalSize: metadata.length,
            Metadata: metadata,
          },
        })
      }
    }
    if (endpoint.startsWith("/posters/")) {
      const palette = endpoint.includes("moon") ? ["#172c4b", "#a9bac9"] : ["#323f32", "#cca375"]
      response.writeHead(200, { "Content-Type": "image/svg+xml" })
      return response.end(
        `<svg xmlns="http://www.w3.org/2000/svg" width="400" height="600" viewBox="0 0 400 600"><defs><linearGradient id="sky" x2="1" y2="1"><stop stop-color="${palette[0]}"/><stop offset="1" stop-color="#080c15"/></linearGradient></defs><path fill="url(#sky)" d="M0 0h400v600H0z"/><circle cx="260" cy="190" r="105" fill="${palette[1]}"/><circle cx="297" cy="170" r="81" fill="${palette[0]}"/><path fill="#080c15" d="M0 430l130-180 90 150 60-70 120 180v90H0z"/><path stroke="${palette[1]}" stroke-opacity=".3" fill="none" d="M0 490h400M0 510h400M0 530h400"/></svg>`
      )
    }
    if (endpoint === "/radarr/api/v3/qualityprofile")
      return respond(response, 200, [
        { id: 4, name: "HD" },
        { id: 7, name: "Ultra HD" },
      ])
    if (endpoint === "/radarr/api/v3/rootfolder")
      return respond(response, 200, [
        { id: 1, path: "/movies" },
        { id: 2, path: "/movies/override" },
      ])
    if (endpoint === "/radarr/api/v3/collection") {
      if (request.method === "GET")
        return respond(response, 200, [{ id: 77, tmdbId: 81000, monitored: collectionMonitored }])
      collectionMonitored = true
      return respond(response, 202, [])
    }
    if (collectionJourney && endpoint === "/radarr/api/v3/movie") {
      if (request.method === "POST") {
        const input = JSON.parse(body)
        assert.equal(input.addOptions.monitor, "movieAndCollection")
        assert.equal(collectionMovies.has(input.tmdbId), false)
        const movie = {
          id: input.tmdbId,
          tmdbId: input.tmdbId,
          title: input.title,
          titleSlug: `collection-${input.tmdbId}`,
          year: input.year,
          hasFile: false,
        }
        collectionMovies.set(movie.tmdbId, movie)
        return respond(response, 201, movie)
      }
      const id = Number(address.searchParams.get("tmdbId"))
      return respond(
        response,
        200,
        id ? (collectionMovies.has(id) ? [collectionMovies.get(id)] : []) : [...collectionMovies.values()]
      )
    }
    if (endpoint === "/radarr/api/v3/movie/lookup") {
      const collectionPart = collectionParts.find(part => `tmdb:${part.id}` === address.searchParams.get("term"))
      if (collectionPart)
        return respond(response, 200, [
          {
            tmdbId: collectionPart.id,
            title: collectionPart.title,
            titleSlug: `collection-${collectionPart.id}`,
            year: Number(collectionPart.release_date.slice(0, 4)),
          },
        ])
      if (["Existing movie", "tmdb:70001"].includes(address.searchParams.get("term")))
        return respond(response, 200, [
          { id: 9001, tmdbId: 70001, title: "Existing movie", titleSlug: "existing-movie", year: 2026, hasFile: true },
        ])
      if (movieLookupMode === "failed") return respond(response, 503, { message: "Radarr unavailable" })
      if (address.searchParams.get("term") === "empty") return respond(response, 200, [])
      const first = {
        images: [{ coverType: "poster", remoteUrl: `${upstreamOrigin}/posters/moon.svg` }],
        tmdbId: movieLookupMode === "reject" ? 999 : 17431,
        title: movieLookupMode === "reject" ? "Rejected movie" : "Moon",
        year: 2009,
        titleSlug: "moon-17431",
        overview: "An astronaut nears the end of his time working alone on the Moon.",
      }
      const additional =
        movieLookupMode === "reject"
          ? []
          : ["The last signal", "Arrival", "The quiet earth", "After the rain", "A distant signal"].map(
              (title, index) => ({
                tmdbId: 20000 + index,
                title,
                year: 2026 - index,
                titleSlug: `fixture-movie-${index}`,
                overview: "Isolated catalog fixture for responsive card layout.",
              })
            )
      const movies = [first, ...additional]
      const term = address.searchParams.get("term")
      return respond(
        response,
        200,
        term?.startsWith("tmdb:") ? movies.filter(movie => movie.tmdbId === Number(term.slice(5))) : movies
      )
    }
    if (endpoint === "/radarr/api/v3/queue/details" && request.method === "GET") return respond(response, 200, [])
    if (endpoint === "/radarr/api/v3/movie" && request.method === "POST") {
      const input = JSON.parse(body)
      if (!input.title)
        return respond(response, 500, { message: "Object reference not set to an instance of an object." })
      if (input.tmdbId === 999)
        return respond(response, 400, [
          { propertyName: "QualityProfileId", errorMessage: "Quality profile does not exist" },
        ])
      const requestedMovie = {
        images: [{ coverType: "poster", remoteUrl: `${upstreamOrigin}/posters/moon.svg` }],
        id: 101,
        tmdbId: input.tmdbId,
        title: input.title,
        titleSlug: input.tmdbId === 17431 ? "moon-17431" : `fixture-movie-${input.tmdbId - 20000}`,
        year: 2009,
        hasFile: false,
      }
      requestedMovies.set(movieConnection, requestedMovie)
      return respond(response, 201, requestedMovie)
    }
    if (endpoint === "/radarr/api/v3/movie" && address.searchParams.has("tmdbId"))
      return respond(
        response,
        200,
        requestedMovies.get(movieConnection)?.tmdbId === Number(address.searchParams.get("tmdbId"))
          ? [requestedMovies.get(movieConnection)]
          : []
      )
    if (
      endpoint.startsWith("/sonarr/api/v3/") &&
      ![
        "/sonarr/api/v3/history/since",
        "/sonarr/api/v3/history",
        "/sonarr/api/v3/system/status",
        "/sonarr/api/v3/episodefile",
      ].includes(endpoint)
    ) {
      assert.equal(request.headers["x-api-key"], "fixture-sonarr-secret")
      if (endpoint === "/sonarr/api/v3/qualityprofile" && request.method === "GET")
        return respond(response, 200, [
          { id: 4, name: "HD" },
          { id: 7, name: "Ultra HD" },
        ])
      if (endpoint === "/sonarr/api/v3/rootfolder" && request.method === "GET")
        return respond(response, 200, [
          { id: 1, path: "/tv" },
          { id: 2, path: "/tv/override" },
        ])
      if (endpoint === "/sonarr/api/v3/series/lookup" && request.method === "GET") {
        if (address.searchParams.get("term") === "empty") return respond(response, 200, [])
        const additional = ["North coast", "Severance", "Station eleven", "Slow horses", "The far shore"].map(
          (title, index) => ({
            ...seriesLookup,
            tvdbId: 40000 + index,
            title,
            year: 2026 - index,
            titleSlug: `fixture-series-${index}`,
          })
        )
        return respond(response, 200, [
          { ...seriesLookup, images: [{ coverType: "poster", remoteUrl: `${upstreamOrigin}/posters/signal.svg` }] },
          ...additional,
        ])
      }
      if (endpoint === "/sonarr/api/v3/series" && request.method === "GET" && address.searchParams.has("tvdbId"))
        return respond(
          response,
          200,
          requestedSeries && requestedSeries.tvdbId === Number(address.searchParams.get("tvdbId"))
            ? [requestedSeries]
            : []
        )
      if (endpoint === "/sonarr/api/v3/series" && request.method === "POST") {
        const input = JSON.parse(body)
        assert.equal(input.tvdbId, seriesLookup.tvdbId)
        assert.equal(requestedSeries, undefined, "A repeated TV request must attach to the existing Sonarr series")
        requestedSeries = {
          ...input,
          images: [{ coverType: "poster", remoteUrl: `${upstreamOrigin}/posters/signal.svg` }],
          id: 31,
          titleSlug: seriesLookup.titleSlug,
          year: seriesLookup.year,
          path: `${input.rootFolderPath}/Signal lost`,
        }
        for (const episode of seriesEpisodes)
          episode.monitored = input.seasons.some(
            season => season.seasonNumber === episode.seasonNumber && season.monitored
          )
        return respond(response, 201, requestedSeries)
      }
      if (endpoint === "/sonarr/api/v3/series/31" && request.method === "GET")
        return respond(response, 200, requestedSeries)
      if (endpoint === "/sonarr/api/v3/series/31" && request.method === "PUT") {
        const input = JSON.parse(body)
        assert.equal(address.searchParams.get("moveFiles"), "false")
        assert.equal(input.path, requestedSeries.path)
        assert.equal(input.qualityProfileId, requestedSeries.qualityProfileId)
        assert.deepEqual(
          input.seasons,
          requestedSeries.seasons,
          "Future monitoring must preserve existing season flags in the series PUT"
        )
        requestedSeries = input
        return respond(response, 202, requestedSeries)
      }
      if (endpoint === "/sonarr/api/v3/seasonpass" && request.method === "POST") {
        const input = JSON.parse(body)
        assert.equal(Object.hasOwn(input, "monitoringOptions"), false, "Season monitoring must preserve episode flags")
        assert.equal(input.series.length, 1)
        assert.equal(input.series[0].id, 31)
        requestedSeries.monitored = input.series[0].monitored
        for (const change of input.series[0].seasons)
          requestedSeries.seasons.find(season => season.seasonNumber === change.seasonNumber).monitored =
            change.monitored
        return respond(response, 200, {})
      }
      if (endpoint === "/sonarr/api/v3/episode" && request.method === "GET") {
        assert.equal(address.searchParams.get("seriesId"), "31")
        return respond(response, 200, seriesEpisodes)
      }
      if (endpoint === "/sonarr/api/v3/queue/details" && request.method === "GET") {
        if (address.searchParams.has("seriesId")) assert.equal(address.searchParams.get("seriesId"), "31")
        return respond(response, 200, [{ seriesId: 31, episodeId: 202 }])
      }
      if (endpoint === "/sonarr/api/v3/episode/monitor" && request.method === "PUT") {
        const input = JSON.parse(body)
        for (const id of input.episodeIds) {
          const episode = seriesEpisodes.find(item => item.id === id)
          assert.ok(episode && !episode.hasFile, "Only missing episodes may become newly monitored")
          episode.monitored = input.monitored
        }
        return respond(response, 200, [])
      }
      if (endpoint === "/sonarr/api/v3/command" && request.method === "POST") {
        const input = JSON.parse(body)
        assert.equal(input.name, "EpisodeSearch")
        assert.ok(
          input.episodeIds.every(
            id => seriesEpisodes.some(episode => episode.id === id && !episode.hasFile) && id !== 202
          ),
          "Episode searches exclude current files and queued episodes"
        )
        return respond(response, 201, { id: 42, ...input })
      }
    }
    if (endpoint === "/lidarr/api/v1/calendar") {
      assert.equal(address.searchParams.get("unmonitored"), "true")
      assert.equal(address.searchParams.get("includeArtist"), "true")
      return respond(
        response,
        200,
        calendarVariant === "off"
          ? []
          : [
              {
                id: 9,
                foreignAlbumId: "33333333-3333-4333-8333-333333333333",
                title: "Tomorrow",
                releaseDate: "2026-11-22T00:00:00Z",
                artist: calendarArtist,
              },
            ]
      )
    }
    if (calendarVariant !== "off" && endpoint.startsWith("/lidarr/api/v1/")) {
      if (endpoint.endsWith("/qualityprofile")) return respond(response, 200, [{ id: 6, name: "Music" }])
      if (endpoint.endsWith("/artist") && request.method === "GET") return respond(response, 200, [calendarArtist])
      if (endpoint.endsWith("/metadataprofile"))
        return respond(response, 200, [
          {
            id: 2,
            name: "Studio albums",
            primaryAlbumTypes: [{ albumType: { name: "Album" }, allowed: true }],
            secondaryAlbumTypes: [{ albumType: { name: "Studio" }, allowed: true }],
            releaseStatuses: [{ releaseStatus: { name: "Official" }, allowed: true }],
          },
        ])
      if (endpoint.endsWith("/rootfolder"))
        return respond(response, 200, [
          {
            id: 1,
            path: "/music",
            defaultMetadataProfileId: 2,
            defaultMonitorOption: "all",
            defaultNewItemMonitorOption: "all",
          },
        ])
      if (endpoint.endsWith("/artist/7") && request.method === "PUT") {
        const input = JSON.parse(body)
        assert.equal(input.path, "/music/Known artist")
        assert.equal(input.qualityProfileId, 6)
        assert.equal(input.rootFolderPath, "/music")
        assert.equal(input.monitorNewItems, "all")
        assert.equal(input.monitored, true)
        if (calendarVariant === "Write rejected")
          return respond(response, 422, [{ errorMessage: "Monitoring rejected" }])
        calendarArtist = input
        return respond(response, 200, input)
      }
      if (endpoint.endsWith("/album")) return respond(response, 200, [])
      if (endpoint.endsWith("/command")) return respond(response, 201, { id: 42 })
    }
    if (["/silo/api/v2/profiles", "/silo-other/api/v2/profiles", "/silo-problem/api/v2/profiles"].includes(endpoint)) {
      assert.equal(request.headers["x-profile-id"], undefined, "Profile discovery must not require a profile")
      assert.equal(request.headers.authorization, "Bearer fixture-created-silo-secret")
      if (profileMode === "empty") return respond(response, 200, { items: [], avatar_upload_enabled: false })
      if (profileMode === "denied") return respond(response, 403, { detail: "Profile access denied" })
      return respond(response, 200, {
        items: [
          { id: "admin-profile", name: "Owner", is_primary: true },
          { id: "second-profile", name: "Second profile", is_primary: false },
        ],
        avatar_upload_enabled: false,
      })
    }
    if (endpoint === "/silo-problem/api/v2/libraries")
      return respond(response, 404, { status: 404, detail: "Profile not found" })
    if (endpoint.startsWith("/plex-down/")) return respond(response, 503, { error: "fixture outage" })
    if (endpoint === "/silo/api/v2/libraries" || endpoint === "/silo-other/api/v2/libraries") {
      if (request.headers["x-profile-id"] === "nonexistent-profile")
        return respond(response, 404, { detail: "Profile not found" })
      if (libraryGate) await libraryGate
      return respond(response, 200, {
        items: endpoint.startsWith("/silo-other/")
          ? [{ id: "other", name: "Other Movies", type: "movies", paths: ["/server/library/Other"] }]
          : [
              { id: "movies", name: "Movies", type: "movies", paths: ["/server/library/Movies"] },
              { id: "tv", name: "TV Shows", type: "series", paths: ["/server/library/TV Shows"] },
            ],
      })
    }
    if (["/silo/api/v2/system/identity", "/silo-other/api/v2/system/identity"].includes(endpoint))
      return respond(response, 200, {
        server_id: endpoint.startsWith("/silo-other/")
          ? "fixture-silo-other-installation"
          : "fixture-silo-installation",
      })
    if (
      [
        "/silo/api/v2/admin/playback-history/capabilities",
        "/silo-other/api/v2/admin/playback-history/capabilities",
      ].includes(endpoint)
    )
      return respond(response, 200, { state: "available", available: true })
    if (["/silo/api/v2/admin/playback-history", "/silo-other/api/v2/admin/playback-history"].includes(endpoint))
      return respond(response, 200, { items: [], page: { has_more: false, next_cursor: null } })
    // Any open page makes the Watching stream watcher read live Silo sessions.
    if (["/silo/api/v2/admin/sessions", "/silo-other/api/v2/admin/sessions"].includes(endpoint))
      return respond(response, 200, { items: [], page: { has_more: false, next_cursor: null } })
    if (endpoint.endsWith("/api/v2/system/info")) return respond(response, 200, { server_version: "v0.9.4-fixture" })
    if (["/silo/api/v2/catalog", "/silo-other/api/v2/catalog"].includes(endpoint))
      return respond(response, 200, { items: [], page: { has_more: false } })
    if (endpoint.startsWith("/silo/api/v2/catalog/items/") || endpoint.startsWith("/silo-other/api/v2/catalog/items/"))
      return respond(
        response,
        200,
        endpoint.endsWith("movie-tmdb-70001") ? { content_id: "movie-tmdb-70001", type: "movie" } : { versions: [] }
      )
    if (["/plex-video/status/sessions", "/plex-live/status/sessions"].includes(endpoint))
      return respond(response, 200, { MediaContainer: { size: 0, Metadata: [] } })
    if (endpoint === "/plex-live/identity")
      return respond(response, 200, { MediaContainer: { machineIdentifier: "live-machine" } })
    if (endpoint === "/plex-video/identity")
      return respond(response, 200, { MediaContainer: { machineIdentifier: "current-video-machine" } })
    if (endpoint === "/plex-video/library/sections/movies/all")
      return respond(response, 200, {
        MediaContainer: {
          size: 2,
          Metadata: [
            { ratingKey: "unrelated", Guid: [{ id: "tmdb://999" }] },
            { ratingKey: "current-video-key", Guid: [{ id: "tmdb://70001" }] },
          ],
        },
      })
    if (endpoint === "/silo/api/v2/scan") {
      if (scanDelay) await wait(scanDelay)
      return respond(response, scanStatus, scanStatus === 202 ? {} : { error: "fixture rejection" })
    }
    if (endpoint === "/plex-live/library/sections")
      return respond(response, 200, {
        MediaContainer: {
          Directory: [
            { key: "music", title: "Music", type: "artist", Location: [{ path: "/server/library/Music" }] },
            { key: "movies", title: "Movies", type: "movie", Location: [{ path: "/server/library/Movies" }] },
          ],
        },
      })
    if (endpoint.startsWith("/plex-live/library/sections/"))
      return respond(response, 200, { MediaContainer: { size: 0, offset: 0, totalSize: 0, Metadata: [] } })
    if (failedArr && endpoint === `/${failedArr}-new/api/v3/history/since`)
      return respond(response, 503, { error: "fixture-created-private-error must not appear" })
    if (endpoint.includes("/api/v3/history/since")) return respond(response, 200, [])
    if (endpoint.includes("/api/v3/history"))
      return respond(response, 200, { records: [], page: 1, pageSize: 20, totalRecords: 0 })
    if (/^\/(radarr|sonarr|lidarr)-new\/api\/v[13]\/qualityprofile$/.test(endpoint))
      return respond(response, 200, [{ id: 4, name: "HD" }])
    if (/^\/(radarr|sonarr|lidarr)-new\/api\/v[13]\/rootfolder$/.test(endpoint))
      return respond(response, 200, [{ id: 1, path: "/media" }])
    if (endpoint.endsWith("/api/v3/system/status") || endpoint.endsWith("/api/v1/system/status"))
      return respond(response, 200, { version: "fixture" })
    if (endpoint.endsWith("/api/v3/movie")) return respond(response, 200, movies("radarr"))
    if (endpoint.includes("/api/v3/movie/"))
      return respond(
        response,
        200,
        movies("radarr").find(title => String(title.id) === endpoint.split("/").at(-1)) || {}
      )
    if (endpoint.endsWith("/api/v3/series")) return respond(response, 200, movies("sonarr"))
    if (endpoint.includes("/api/v3/series/"))
      return respond(
        response,
        200,
        movies("sonarr").find(title => String(title.id) === endpoint.split("/").at(-1)) || {}
      )
    if (endpoint.endsWith("/api/v3/episodefile")) {
      const title = manifest.titles.find(
        item => item.kind === "sonarr" && String(item.id) === address.searchParams.get("seriesId")
      )
      return respond(response, 200, title?.files || [])
    }
    if (endpoint.startsWith("/discord/api/webhooks/"))
      return respond(
        response,
        request.method === "POST" ? 204 : 200,
        request.method === "POST" ? undefined : { id: "fixture", type: 1 }
      )
    failures.push(`Unexpected upstream ${request.method} ${endpoint}`)
    return respond(response, 404, { error: "Unexpected fixture route" })
  })
  upstreamOrigin = `http://127.0.0.1:${await listen(upstream)}`
  const key = path.join(directory, "plex.key")
  const cert = path.join(directory, "plex.crt")
  // The certificate and proxy exist only inside this run's scratch directory.
  await command("fixture: create Plex TLS certificate", "openssl", [
    "req",
    "-x509",
    "-newkey",
    "rsa:2048",
    "-nodes",
    "-keyout",
    key,
    "-out",
    cert,
    "-days",
    "1",
    "-subj",
    "/CN=plex.tv",
    "-addext",
    "subjectAltName=DNS:plex.tv,DNS:api.themoviedb.org,DNS:coverartarchive.org",
    "-addext",
    "basicConstraints=critical,CA:TRUE",
  ])
  oauth = https.createServer({ key: await readFile(key), cert: await readFile(cert) }, (request, response) => {
    const endpoint = new URL(request.url, "https://plex.tv").pathname
    requests.push({
      method: request.method,
      path: `${request.headers.host}${endpoint}`,
      clientIdSet: Boolean(request.headers["x-plex-client-identifier"]),
    })
    if (request.headers.host === "coverartarchive.org") {
      assert.match(
        endpoint,
        /^\/release-group\/(22222222-2222-4222-8222-222222222222|33333333-3333-4333-8333-333333333333)\/front-500$/
      )
      assert.equal(request.headers["x-plex-token"], undefined)
      assert.equal(request.headers["x-api-key"], undefined)
      response.writeHead(200, { "Content-Type": "image/png" })
      return response.end(
        Buffer.from(
          "iVBORw0KGgoAAAANSUhEUgAAACAAAAAgCAMAAABEpIrGAAAAD1BMVEXgdmL/7sd2SJ5EL18mGDWM5M46AAAAWElEQVR4nN3KSQ6AMAxDUbvx/c+MylBKWhKxQYi/tB/w01hL7oCQsSATkQEyEW+C0pqJ0oercu8Bop4AW7sF1poDMye0h+Gu6QyTX32QFNwb6Il8GJYPggVcegZ5DEDqlQAAAABJRU5ErkJggg==",
          "base64"
        )
      )
    }
    if (endpoint.startsWith("/3/")) {
      assert.equal(new URL(request.url, "https://api.themoviedb.org").searchParams.get("api_key"), tmdbKey)
      if (endpoint === "/3/configuration")
        return respond(response, 200, {
          images: {
            secure_base_url: "https://image.tmdb.org/t/p/",
            poster_sizes: ["w342"],
            backdrop_sizes: ["w300", "w780", "w1280", "original"],
          },
        })
      if (endpoint === "/3/collection/81000")
        return collectionUnavailable
          ? respond(response, 503, { error: "TMDB unavailable" })
          : respond(response, 200, { id: 81000, name: "Star Wars Collection", parts: collectionParts })
      if (endpoint === "/3/movie/81001")
        return respond(response, 200, {
          id: 81001,
          title: "Star Wars",
          release_date: "1977-05-25",
          overview: "A young farmer joins the rebellion.",
          poster_path: "/moon.svg",
          belongs_to_collection: { id: 81000, name: "Star Wars Collection" },
        })
      if (endpoint === "/3/movie/17431")
        return respond(response, 200, {
          id: 17431,
          imdb_id: "tt1182345",
          title: "Moon",
          tagline: "The last place you'd ever expect to find yourself.",
          overview: "An astronaut nears the end of his time working alone on the Moon.",
          runtime: 97,
          genres: [{ name: "Science Fiction" }, { name: "Drama" }],
          vote_average: 7.6,
          status: "Released",
          release_date: "2009-06-12",
          poster_path: "/moon.svg",
          backdrop_path: "/moon-wide.svg",
        })
      if (endpoint.startsWith("/3/find/")) {
        assert.equal(new URL(request.url, "https://api.themoviedb.org").searchParams.get("external_source"), "tvdb_id")
        return respond(response, 200, { tv_results: endpoint === "/3/find/1234" ? [{ id: 77 }] : [] })
      }
      if (endpoint === "/3/tv/77")
        return respond(response, 200, {
          id: 77,
          name: "Signal lost",
          overview: "A remote research crew follows a signal that should not exist.",
          episode_run_time: [52],
          genres: [{ name: "Mystery" }, { name: "Sci-Fi & Fantasy" }],
          vote_average: 8.1,
          status: "Returning Series",
          first_air_date: "2024-03-01",
          number_of_seasons: 3,
          poster_path: "/signal.svg",
          backdrop_path: "/signal-wide.svg",
          external_ids: { imdb_id: "tt0000077", tvdb_id: 1234 },
        })
      if (endpoint === "/3/trending/tv/day")
        return respond(response, 200, {
          results: [
            { id: 77, name: "Signal lost" },
            { id: 78, name: "Unmapped series" },
          ],
        })
      if (endpoint === "/3/tv/78/external_ids") return respond(response, 200, { tvdb_id: null })
      if (endpoint === "/3/tv/77/external_ids") return respond(response, 200, { tvdb_id: 1234 })
      if (["/3/trending/movie/day", "/3/movie/upcoming"].includes(endpoint))
        return respond(response, 200, { results: [{ id: 17431, title: "Moon", poster_path: "/moon.svg" }] })
      if (endpoint.startsWith("/3/movie/")) return respond(response, 404, { status_code: 34 })
      failures.push(`Unexpected TMDB ${endpoint}`)
      return respond(response, 404, {})
    }
    if (request.method === "POST" && endpoint === "/api/v2/pins") {
      plexClaimed = false
      return respond(response, 201, { id: 42, code: "fixture-pin" })
    }
    if (request.method === "GET" && endpoint === "/api/v2/pins/42")
      return respond(response, plexExpired ? 404 : 200, { authToken: plexClaimed ? "fixture-owner-token" : "" })
    failures.push(`Unexpected OAuth ${request.method} ${endpoint}`)
    return respond(response, 404, {})
  })
  const tlsPort = await listen(oauth)
  proxy = http.createServer((request, response) => {
    failures.push(`Unexpected proxy HTTP ${request.url}`)
    response.writeHead(502).end()
  })
  proxy.on("connect", (request, client, head) => {
    if (!["plex.tv:443", "api.themoviedb.org:443", "coverartarchive.org:443"].includes(request.url)) {
      failures.push(`Blocked nonfixture CONNECT ${request.url}`)
      client.end("HTTP/1.1 403 Forbidden\r\n\r\n")
      return
    }
    const target = net.connect(tlsPort, "127.0.0.1", () => {
      client.write("HTTP/1.1 200 Connection Established\r\n\r\n")
      if (head.length) target.write(head)
      client.pipe(target)
      target.pipe(client)
    })
    sockets.add(target)
    target.on("close", () => sockets.delete(target))
    target.on("error", () => client.destroy())
    client.on("error", () => target.destroy())
  })
  return { proxyURL: `http://127.0.0.1:${await listen(proxy)}`, certificate: cert }
}
async function start(proxyURL, certificate, publicURLConfigured = true) {
  phase("application: start real binary")
  const port = await unusedPort()
  origin = `http://127.0.0.1:${port}`
  const offset = new Date().getUTCHours() - 12
  const zone = offset === 0 ? "Etc/GMT" : `Etc/GMT${offset > 0 ? "+" : ""}${offset}`
  server = spawn(process.env.CURATEBRR_BINARY, ["--config-dir", directory, "serve"], {
    env: {
      ...process.env,
      CURATEBRR__HOST: "127.0.0.1",
      CURATEBRR__PORT: String(port),
      CURATEBRR__ANCHOR_PATH: path.join(directory, "anchor"),
      CURATEBRR__REFRESH_QUIET_PERIOD: "2m",
      CURATEBRR__PASS_INTERVAL: "24h",
      CURATEBRR__ARR_POLL_INTERVAL: "24h",
      CURATEBRR__WATCH_POLL_INTERVAL: "24h",
      CURATEBRR__TIME_ZONE: zone,
      CURATEBRR__COMPARE_TIME: "23:59",
      CURATEBRR__PUBLIC_URL: publicURLConfigured ? origin : "",
      CURATEBRR__TMDB_API_KEY: tmdbConfigured ? tmdbKey : "",
      CURATEBRR__FANART_API_KEY: "",
      HTTPS_PROXY: proxyURL,
      HTTP_PROXY: "",
      NO_PROXY: "127.0.0.1,localhost",
      SSL_CERT_FILE: certificate,
    },
    stdio: ["ignore", "pipe", "pipe"],
  })
  children.add(server)
  server.stdout.on("data", chunk => {
    appLog += chunk
  })
  server.stderr.on("data", chunk => {
    appLog += chunk
  })
  await until(async () => {
    if (server.exitCode !== null) throw new Error("Isolated application exited before readiness")
    try {
      return (await fetchWithTimeout(`${origin}/health`)).ok
    } catch {
      return false
    }
  }, "Isolated application did not become ready")
}
async function stop() {
  if (!server || server.exitCode !== null) return
  phase("cleanup: stop owned Go child")
  const exited = new Promise(resolve => server.once("exit", resolve))
  server.kill("SIGTERM")
  try {
    await bounded("Go child SIGTERM", () => exited, CLEANUP_MS)
  } catch {
    server.kill("SIGKILL")
    await bounded("Go child SIGKILL", () => exited, CLEANUP_MS)
  } finally {
    children.delete(server)
  }
}
async function capture(name, expected, element, fullPage = true) {
  phase(`capture: ${name}`)
  const target = path.join(evidence, `${name}.png`)
  await bounded(`capture ${name}`, () =>
    element
      ? element.screenshot({ path: target, timeout: WAIT_MS })
      : page.screenshot({ path: target, fullPage, timeout: WAIT_MS })
  )
  assert.equal(
    await bounded("check captured viewport overflow", () =>
      page.evaluate(
        () =>
          document.documentElement.scrollWidth > innerWidth ||
          [...document.querySelectorAll(".dialog")].some(dialog => dialog.scrollWidth > dialog.clientWidth)
      )
    ),
    false,
    `No horizontal overflow in ${name}`
  )
  captures.push({ path: target, viewport: page.viewportSize(), expected })
  if (element && (name.startsWith("t6-artist-") || name.startsWith("t6-movie-"))) {
    await capture(`${name}-page`, expected)
  }
}
async function captureDialogTop(name, expected) {
  await step(`dialog: scroll to top for ${name}`, () =>
    page.getByRole("dialog").evaluate(dialog => {
      dialog.scrollTop = 0
    })
  )
  await capture(name, expected)
}
async function navigate(name) {
  phase(`navigate: ${name}`)
  const phone = page.viewportSize().width < 651
  const tabs = page.getByRole("navigation", { name: "Primary" })
  const primary = phone && (await tabs.getByRole("link", { name, exact: true }).count()) > 0
  const navigation = primary ? tabs : page.getByRole("navigation", { name: "Workspace navigation" })
  if (phone && !primary) {
    await step("navigation: open phone drawer", () =>
      page.getByRole("button", { name: /^More(?:, needs attention)?$/ }).click()
    )
    assert.equal(
      await navigation
        .getByRole("link")
        .first()
        .evaluate(element => element === document.activeElement),
      true,
      "Opening the phone drawer moves keyboard focus to navigation"
    )
  }
  const label = name
  await step(`click: ${label}`, () =>
    navigation
      .getByRole("link", { name: new RegExp(`^${label}(?:, \\d+ (?:open|held))?$`) })
      .click({ timeout: WAIT_MS })
  )
  await step(`wait for: ${name} heading`, () =>
    page.getByRole("heading", { name, exact: true }).waitFor({ timeout: WAIT_MS })
  )
  await step("wait for: Loading... hidden", () =>
    page.getByText("Loading...", { exact: true }).first().waitFor({ timeout: WAIT_MS, state: "hidden" })
  )
}
async function responseAfter(action, endpoint, method = "POST") {
  phase(`action request: ${method} ${endpoint}`)
  const pending = page.waitForResponse(
    response => new URL(response.url()).pathname === endpoint && response.request().method() === method,
    { timeout: WAIT_MS }
  )
  pending.catch(() => {}) // The action may fail before its response waiter settles.
  await step(`action: ${method} ${endpoint}`, action)
  return pending
}
async function closeDialog(label = "Cancel") {
  phase("dialog: close and wait for closure")
  await step(`click: ${label}`, () =>
    page.getByRole("dialog").getByRole("button", { name: label, exact: true }).click({ timeout: WAIT_MS })
  )
  await step("wait for: dialog hidden", () => page.getByRole("dialog").waitFor({ timeout: WAIT_MS, state: "hidden" }))
}
async function savedConnections() {
  const response = await api("get", `${origin}/api/connections`)
  assert.equal(response.status(), 200)
  return readAPIJSON(response)
}

async function exercise() {
  const transport = await createUpstreams()
  await fixture("seed")
  manifest = JSON.parse(
    await step("fixture: read seeded manifest", () => readFile(path.join(directory, "fixture.json"), "utf8"))
  )
  await step("fixture: create storage anchor", () =>
    writeFile(path.join(directory, "anchor"), "fixture storage present\n")
  )
  await start(transport.proxyURL, transport.certificate)
  const browserServer = await step("browser: launch owned headless Chromium", () =>
    chromium.launchServer({ headless: true, timeout: WAIT_MS })
  )
  browserProcess = browserServer.process()
  browser = await step("browser: connect to owned Chromium", () =>
    chromium.connect(browserServer.wsEndpoint(), { timeout: WAIT_MS })
  )
  context = await step("browser: create isolated context", () =>
    browser.newContext({ viewport: { width: 1440, height: 900 }, colorScheme: "dark" })
  )
  context.setDefaultTimeout(WAIT_MS)
  context.setDefaultNavigationTimeout(WAIT_MS)
  context.on("page", tab => {
    console.log(`PAGE EVENT +${Date.now() - startedAt}ms count=${context.pages().length}`)
    tab.on("dialog", dialog => {
      failures.push("Unexpected native browser dialog")
      console.error(`NATIVE DIALOG +${Date.now() - startedAt}ms type=${dialog.type()}`)
      void bounded("dismiss owned native dialog", () => dialog.dismiss()).catch(error =>
        console.error(redact(error.message))
      )
    })
  })
  await step("TMDB fixture: serve offline images", () =>
    context.route("https://image.tmdb.org/**", route => {
      const wide = route.request().url().includes("-wide")
      const [width, height] = wide ? [1280, 720] : [342, 513]
      return route.fulfill({
        contentType: "image/svg+xml",
        body: `<svg xmlns="http://www.w3.org/2000/svg" width="${width}" height="${height}"><defs><linearGradient id="g" x2="1" y2="1"><stop stop-color="#2a4a6b"/><stop offset="1" stop-color="#0b1220"/></linearGradient></defs><path fill="url(#g)" d="M0 0h${width}v${height}H0z"/><circle cx="${width * 0.7}" cy="${height * 0.35}" r="${height * 0.2}" fill="#a9bac9"/><path fill="#080c15" d="M0 ${height * 0.75}l${width * 0.3}-${height * 0.25} ${width * 0.25} ${height * 0.18} ${width * 0.2}-${height * 0.1} ${width * 0.25} ${height * 0.2}V${height}H0z"/></svg>`,
      })
    })
  )
  await step("Plex fixture: register offline approval page", () =>
    context.route("https://app.plex.tv/**", async route => {
      if (new URL(route.request().url()).pathname === "/approve") {
        plexClaimed = true
        await bounded("serve Plex approval receipt", () =>
          route.fulfill({
            contentType: "text/html",
            body: "<h1>Plex authorization complete</h1><p>Return to curatebrr.</p>",
          })
        )
      } else {
        await bounded("serve Plex approval form", () =>
          route.fulfill({
            contentType: "text/html",
            body: "<h1>Plex owner authorization fixture</h1><form action='https://app.plex.tv/approve'><button>Authorize curatebrr</button></form>",
          })
        )
      }
    })
  )
  page = await newPage("main")
  const browserErrors = []
  page.on("pageerror", error => browserErrors.push(error.message))
  page.on("request", request => {
    if (new URL(request.url()).pathname === "/api/requests" && request.method() === "POST")
      requestSubmissions.push(request.postDataJSON())
  })
  await step("main: navigate DOMContentLoaded", () =>
    page.goto(origin, { waitUntil: "domcontentloaded", timeout: WAIT_MS })
  )
  await step("wait for: Sign in", () =>
    page.getByRole("heading", { name: "Sign in", exact: true }).waitFor({ timeout: WAIT_MS })
  )
  await capture("01-sign-in-desktop", "Local owner sign-in, masked password field and Plex connection-only note")
  await step("viewport: 390x844", () => page.setViewportSize({ width: 390, height: 844 }))
  await capture("02-sign-in-phone", "Sign-in form fits the phone viewport")
  await step("fill: Username", () => page.getByLabel("Username", { exact: true }).fill(username, { timeout: WAIT_MS }))
  await step("fill: Password", () => page.getByLabel("Password", { exact: true }).fill(password, { timeout: WAIT_MS }))
  await step("click: Sign in", () =>
    page.getByRole("button", { name: "Sign in", exact: true }).click({ timeout: WAIT_MS })
  )
  await step("wait for: Home", () =>
    page.getByRole("heading", { name: "Home", exact: true }).waitFor({ timeout: WAIT_MS })
  )
  assert.equal(new URL(page.url()).pathname, "/")
  await navigate("Activity")
  assert.equal(new URL(page.url()).pathname, "/activity")
  await until(
    async () => (await bounded("read browser state", () => page.locator(".activityrow").count())) === 9,
    "All persisted activity fixtures must be visible"
  )
  const initial = await apiJSON(`${origin}/api/ui/activity`)
  const initialServers = await apiJSON(`${origin}/api/servers`)
  for (const server of initialServers.items) {
    assert.ok(server.lastPass && server.nextPass)
    assert.equal(
      Date.parse(server.nextPass) - Date.parse(server.lastPass),
      24 * 60 * 60 * 1000,
      "Next pass uses the real configured 24-hour interval"
    )
  }
  assert.deepEqual(
    [...new Set(initial.items.map(row => row.state))].sort(),
    [
      "Waiting",
      "Held",
      "Sent",
      "Sent to new location",
      "Left to Silo's daily scan",
      "Confirmed",
      "Retried",
      "Mismatch",
    ].sort()
  )
  assert.equal(initial.items.find(row => row.sourceKind === "lidarr").state, "Sent")
  assert.equal(
    initial.items.find(row => row.sourceKind === "lidarr").detail,
    "Upgrade",
    "Native upgrade metadata is rendered without adding music confirmation"
  )
  passed("sign-in opens Home and Activity navigation shows every persisted per-server state and sent-only Lidarr")
  await navigate("Connections")
  await page.getByRole("button", { name: "Edit Radarr", exact: true }).click()
  const radarrDefaultsEditor = page.getByRole("dialog", { name: "Edit Radarr", exact: true })
  await radarrDefaultsEditor.getByLabel("Quality profile", { exact: true }).selectOption("4")
  await radarrDefaultsEditor.getByLabel("Root folder", { exact: true }).selectOption("/movies")
  await radarrDefaultsEditor.getByRole("button", { name: "Save connection", exact: true }).click()
  await radarrDefaultsEditor.waitFor({ state: "hidden" })
  await navigate("Activity")
  await presentTMDBAttribution({
    page,
    navigate,
    capture,
    until,
    key: tmdbKey,
    provision: async () => {
      await stop()
      tmdbConfigured = true
      await start(transport.proxyURL, transport.certificate)
      await page.goto(origin, { waitUntil: "domcontentloaded" })
    },
  })
  passed("Present TMDB attribution without exposing its credential")
  await monitorArtistFromAlbumCard({
    page,
    navigate,
    capture,
    requests,
    configure: variant => {
      calendarVariant = variant
      calendarArtist = {
        id: 7,
        foreignArtistId: "22222222-2222-4222-8222-222222222222",
        artistName: "Known artist",
        monitored: variant === "Already monitored artist",
        qualityProfileId: 6,
        metadataProfileId: 2,
        rootFolderPath: "/music",
        path: "/music/Known artist",
      }
    },
  })
  calendarVariant = "off"
  passed("Monitor an artist from an album card")
  await completeRequestJourneys({
    page,
    navigate,
    capture,
    configure: status => {
      artistVariant = status
    },
  })
  const handoff = requests.length
  await page.reload({ waitUntil: "domcontentloaded" })
  await page.getByLabel("Search titles", { exact: true }).waitFor()
  const returned = page.waitForResponse(response => new URL(response.url()).pathname === "/api/groups")
  await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")))
  assert.equal((await returned).status(), 200)
  await page.getByRole("heading", { name: "Search", exact: true }).waitFor()
  assert.deepEqual(
    requests
      .slice(handoff)
      .filter(request => request.path.startsWith("/lidarr/"))
      .map(r => r.path),
    []
  )
  passed("Complete request journeys in the existing workspace")
  await fixture("managed-title")
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
    await navigate("Search")
    await page.reload({ waitUntil: "domcontentloaded" })
    await page.getByLabel("Search titles", { exact: true }).fill("Existing movie")
    await page.getByRole("button", { name: "Search", exact: true }).click()
    await page.getByRole("link", { name: "View movie: Existing movie", exact: true }).click()
    await page.waitForURL(url => url.pathname === "/movie/70001")
    const detail = page.getByRole("article", { name: "Existing movie", exact: true })
    await detail.getByRole("link", { name: "Open Silo", exact: true }).waitFor()
    await detail.getByRole("link", { name: "Open Plex Video", exact: true }).waitFor()
    await detail.getByRole("link", { name: "Open Radarr", exact: true }).waitFor()
    await detail.getByText("In Radarr", { exact: true }).waitFor()
    await detail.getByText("No TMDB match for this title.", { exact: true }).waitFor()
    assert.equal(await detail.getByRole("link", { name: "Open saved request", exact: true }).count(), 0)
    const records = await apiJSON(`${origin}/api/requests`)
    assert.equal(
      records.some(record => record.tmdbId === 70001),
      false
    )
    await capture(
      `t6-movie-existing-no-request-${width}`,
      "Existing managed movie page without a saved request or TMDB match shows In Radarr and live Silo, Plex and Radarr links",
      detail
    )
  }
  await fixture("managed-title-cleanup")
  passed("Existing managed movie page has live Silo, Plex and Radarr links without a saved request")

  for (const [device, viewport] of [
    ["desktop", { width: 1440, height: 900 }],
    ["phone", { width: 390, height: 844 }],
  ]) {
    await step(`viewport: ${viewport.width}x${viewport.height}`, () => page.setViewportSize(viewport))
    for (const [index, name] of ["Activity", "Mismatches", "Media servers", "Connections", "Account"].entries()) {
      await navigate(name)
      await capture(
        `${String(index + 3).padStart(2, "0")}-${name.toLowerCase().replaceAll(" ", "-")}-${device}`,
        `${name} overview with real persisted data at ${viewport.width}px`
      )
      if (device === "phone" && ["Activity", "Connections"].includes(name)) {
        await step("scroll: lower phone rows", () =>
          page.evaluate(() => {
            const pane = document.querySelector(".reading-pane")
            pane?.scrollTo(0, pane.scrollHeight)
            window.scrollTo(0, document.documentElement.scrollHeight)
          })
        )
        await capture(
          `${name.toLowerCase()}-phone-lower`,
          "Lower rows and the phone navigation control remain readable"
        )
      }
    }
    if (device === "phone")
      await step("navigation: inspect phone drawer", () =>
        page.getByRole("button", { name: /^More(?:, needs attention)?$/ }).click()
      )
    const nav = page.getByRole("navigation", { name: "Workspace navigation" })
    assert.equal(
      await bounded("read active navigation", () =>
        nav.getByRole("link", { name: "Account", exact: true }).getAttribute("aria-current")
      ),
      "page"
    )
    if (device === "phone")
      await step("navigation: close inspected phone drawer", () =>
        nav.getByRole("link", { name: "Account", exact: true }).click()
      )
  }
  passed("all five existing workspace overviews remain reachable at 1440x900 and 390x844 with active navigation")

  const titleRequest = () => page.getByRole("dialog", { name: /^Request / })
  const setSeason = async (number, pressed) => {
    const toggle = titleRequest().getByRole("switch", { name: `Season ${number}`, exact: true })
    if (((await toggle.getAttribute("aria-checked")) === "true") !== pressed) await toggle.click()
  }
  const requestDetails = () => page.locator("article.title-page")
  const requestBlock = () => requestDetails().getByRole("region", { name: "Request", exact: true })
  const lastWrite = endpoint =>
    JSON.parse(requests.filter(request => request.method === "POST" && request.path === endpoint).at(-1).body)
  const captureWidths = async (name, expected) => {
    for (const viewport of [
      { width: 390, height: 844 },
      { width: 1440, height: 900 },
    ]) {
      await step(`viewport: ${name} ${viewport.width}`, () => page.setViewportSize(viewport))
      await step(`capture origin: ${name} ${viewport.width}`, () =>
        page.evaluate(() => {
          window.scrollTo(0, 0)
          document.querySelector(".reading-pane")?.scrollTo(0, 0)
        })
      )
      await capture(`v02-${name}-${viewport.width}`, expected)
    }
  }
  const searchTitles = async term => {
    await until(
      async () =>
        (await page.getByLabel("Search titles", { exact: true }).inputValue()) ===
        (new URL(page.url()).searchParams.get("term") ?? ""),
      "Search box shows the URL term before typing"
    )
    await step(`title lookup: ${term}`, () => page.getByLabel("Search titles", { exact: true }).fill(term))
    const pending = [movieConnection, tvConnection].map(connection =>
      page.waitForResponse(
        response => {
          const address = new URL(response.url())
          return (
            address.pathname === "/api/requests/search" &&
            address.searchParams.get("connectionId") === connection.id &&
            address.searchParams.get("term") === term
          )
        },
        { timeout: WAIT_MS }
      )
    )
    for (const response of pending) response.catch(() => {})
    await step("title lookup: search", () => page.getByRole("button", { name: "Search", exact: true }).click())
    await step("title lookup: both arr results settled", () => Promise.all(pending))
    await until(
      async () => !(await page.getByRole("button", { name: "Search", exact: true }).isDisabled()),
      "Search results finish rendering"
    )
  }
  const openTitlePage = name => step(`title page: ${name}`, () => page.getByRole("link", { name, exact: true }).click())
  const openTitle = async name => {
    await openTitlePage(name)
    await step("title page: open request popup", () =>
      page.getByRole("button", { name: /^Request( options)?$/ }).click()
    )
    await step("title page: request form ready", () =>
      titleRequest().getByRole("link", { name: "Change defaults", exact: true }).waitFor()
    )
  }
  const closeTitle = async () => {
    if (await titleRequest().count())
      await titleRequest().getByRole("button", { name: "Close panel", exact: true }).click()
    await step("title page: back", () => page.goBack())
    await step("title page: results restored", () =>
      page.getByRole("region", { name: "Movies", exact: true }).getByRole("link").first().waitFor()
    )
  }
  const saveDefaults = async (kind, profile, root) => {
    await step(`${kind} defaults: open`, () =>
      titleRequest().getByRole("link", { name: "Change defaults", exact: true }).click()
    )
    const dialog = page.getByRole("dialog", { name: /^Edit / })
    await step(`${kind} defaults: profile`, () =>
      dialog.getByLabel("Quality profile", { exact: true }).first().selectOption(profile)
    )
    await step(`${kind} defaults: root`, () =>
      dialog.getByLabel("Root folder", { exact: true }).first().selectOption(root)
    )
    await step(`${kind} defaults: save`, () =>
      dialog.getByRole("button", { name: "Save connection", exact: true }).click()
    )
    await step(`${kind} defaults: closed`, () => dialog.waitFor({ state: "hidden" }))
    await step(`${kind} defaults: return to title`, () => page.goBack())
    await step(`${kind} defaults: reopen request popup`, () =>
      page.getByRole("button", { name: /^Request( options)?$/ }).click()
    )
    await step(`${kind} defaults: request form ready`, () =>
      titleRequest().getByRole("link", { name: "Change defaults", exact: true }).waitFor()
    )
  }
  const savedRequest = async () => {
    const link = titleRequest().getByRole("link", { name: "Open saved request", exact: true })
    await step("request: accepted saved link", () => link.waitFor())
    const href = await link.getAttribute("href")
    const url = new URL(href, origin)
    assert.equal(url.pathname, "/requests")
    assert.ok(url.searchParams.get("requestId"), "Every saved request has a durable identity")
    return { link, url, id: url.searchParams.get("requestId") }
  }
  await navigate("Search")
  const requestConnections = await savedConnections()
  const movieConnection = requestConnections.find(connection => connection.name === "Radarr")
  const tvConnection = requestConnections.find(connection => connection.name === "Sonarr")
  for (const [label, connection] of [
    ["Radarr connection", movieConnection],
    ["Sonarr connection", tvConnection],
  ]) {
    const selector = page.getByLabel(label, { exact: true })
    if (await selector.count()) await step(`search: choose ${label}`, () => selector.selectOption(connection.id))
  }
  await searchTitles("Moon")
  await step("search: movie result", () => page.getByRole("link", { name: "View movie: Moon", exact: true }).waitFor())
  await step("search: TV result", () => page.getByRole("link", { name: "View TV: Signal lost", exact: true }).waitFor())
  await step("search: movie group", () => page.getByRole("region", { name: "Movies", exact: true }).waitFor())
  await step("search: TV group", () => page.getByRole("region", { name: "TV", exact: true }).waitFor())
  await captureWidths(
    "search",
    "Search groups movie and TV results with sidebar navigation and no invented availability counts"
  )

  for (const viewport of [
    { width: 1001, height: 900 },
    { width: 1099, height: 900 },
    { width: 1100, height: 900 },
    { width: 1440, height: 900 },
    { width: 390, height: 844 },
  ]) {
    await step(`scrolled results: viewport ${viewport.width}`, () => page.setViewportSize(viewport))
    await step("scrolled results: start from the top", () =>
      page.evaluate(() => {
        window.scrollTo(0, 0)
        document.querySelector(".reading-pane")?.scrollTo(0, 0)
      })
    )
    await step("scrolled results: reach TV result", () =>
      page
        .getByRole("link", { name: "View TV: Signal lost", exact: true })
        .evaluate(element => element.scrollIntoView({ block: "center" }))
    )
    const beforeOpen = await page.evaluate(() => scrollY + (document.querySelector(".reading-pane")?.scrollTop ?? 0))
    assert.ok(beforeOpen > 0, "Open the title after scrolling the results")
    await openTitlePage("View TV: Signal lost")
    assert.equal(new URL(page.url()).pathname, "/tv/1234")
    await until(
      () =>
        page.getByRole("heading", { level: 1, name: "Signal lost", exact: true }).evaluate(heading => {
          const rect = heading.getBoundingClientRect()
          return rect.top >= 0 && rect.bottom <= innerHeight && rect.left >= 0 && rect.right <= innerWidth
        }),
      `Title page opens at its heading at ${viewport.width}px after scrolled results`
    )
    await capture(
      `title-page-from-scrolled-${viewport.width}`,
      "Opening a scrolled result shows the title page from its top",
      undefined,
      false
    )
    await closeTitle()
    await until(
      async () =>
        Math.abs(
          (await page.evaluate(() => scrollY + (document.querySelector(".reading-pane")?.scrollTop ?? 0))) - beforeOpen
        ) <= 2,
      `Back returns Search to the same scroll position at ${viewport.width}px`
    )
    assert.equal(new URL(page.url()).searchParams.get("term"), "Moon", "Back keeps the Search term in the URL")
    await capture(
      `search-back-restored-${viewport.width}`,
      "Back from a title page returns to the same Search results and scroll position",
      undefined,
      false
    )
    captures.at(-1).scrollProof = {
      beforeOpen,
      afterBack: await page.evaluate(() => scrollY + (document.querySelector(".reading-pane")?.scrollTop ?? 0)),
    }
  }
  await step("search history: new term", async () => {
    await page.getByLabel("Search titles", { exact: true }).fill("Arrival")
    const searched = page.waitForResponse(
      response => response.url().includes("/api/requests/search") && response.url().includes("term=Arrival")
    )
    await page.getByRole("button", { name: "Search", exact: true }).click()
    await searched
  })
  await until(() => new URL(page.url()).searchParams.get("term") === "Arrival", "Search puts the new term in the URL")
  await step("search history: back", () => page.goBack())
  await until(
    async () =>
      new URL(page.url()).searchParams.get("term") === "Moon" &&
      (await page.getByLabel("Search titles", { exact: true }).inputValue()) === "Moon",
    "Back restores the earlier term in the URL and the search box"
  )
  await step("movie journey: desktop viewport", () => page.setViewportSize({ width: 1440, height: 900 }))

  await openTitle("View movie: Moon")
  await saveDefaults("Movie", "4", "/movies")
  assert.equal(await titleRequest().getByLabel("Quality profile", { exact: true }).inputValue(), "4")
  assert.equal(await titleRequest().getByLabel("Root folder", { exact: true }).inputValue(), "/movies")
  await captureWidths("movie-popup-prefilled", "Movie request popup opens with the saved defaults selected")
  await step("movie request: override profile", () =>
    titleRequest().getByLabel("Quality profile", { exact: true }).selectOption("7")
  )
  await step("movie request: override root", () =>
    titleRequest().getByLabel("Root folder", { exact: true }).selectOption("/movies/override")
  )
  await step("movie panel: capture origin", () =>
    page.evaluate(() => {
      window.scrollTo(0, 0)
      document.querySelector(".reading-pane")?.scrollTo(0, 0)
    })
  )
  await capture(
    "v02-movie-panel-1440",
    "Movie request popup shows per-request profile and root overrides before submission"
  )
  const movieAddsBefore = outboundCount(request => request.method === "POST" && request.path === "/radarr/api/v3/movie")
  await step("movie request: submit", () =>
    titleRequest().getByRole("button", { name: "Request movie", exact: true }).click()
  )
  const movieSaved = await savedRequest()
  assert.equal(
    await titleRequest().getByRole("button", { name: "Request accepted", exact: true }).isDisabled(),
    true,
    "Accepted movies retain their existing disabled submission state"
  )
  assert.equal(
    outboundCount(request => request.method === "POST" && request.path === "/radarr/api/v3/movie"),
    movieAddsBefore + 1
  )
  const addedMovie = lastWrite("/radarr/api/v3/movie")
  assert.equal(addedMovie.qualityProfileId, 7)
  assert.equal(addedMovie.rootFolderPath, "/movies/override")
  assert.equal(addedMovie.addOptions.monitor, "movieOnly")
  assert.equal(addedMovie.addOptions.searchForMovie, true)
  await step("movie request: open durable record", () => movieSaved.link.click())
  await step("movie request: title page URL", () => page.waitForURL(url => url.pathname === "/movie/17431"))
  await step("movie request: reload durable record", () => page.reload({ waitUntil: "domcontentloaded" }))
  await step("movie request: persisted details", () => requestBlock().waitFor())
  await requestDetails().getByRole("heading", { name: "Moon", exact: true, level: 1 }).waitFor()
  const movieRecord = await apiJSON(`${origin}/api/requests/${movieSaved.id}`)
  assert.equal(movieRecord.state, "accepted")
  assert.equal(movieRecord.qualityProfileId, 7)
  assert.equal(movieRecord.rootFolderPath, "/movies/override")
  await capture(
    "t6-movie-reloaded-1440",
    "Desktop movie request retains its settings after reopening and reload",
    requestDetails()
  )

  await navigate("Search")
  await searchTitles("Signal lost")
  await openTitle("View TV: Signal lost")
  await saveDefaults("TV", "7", "/tv")
  await captureWidths("tv-popup-none", "TV request popup starts with every season switch off")
  await step("TV request: override profile", () =>
    titleRequest().getByLabel("Quality profile", { exact: true }).selectOption("4")
  )
  await step("TV request: override root", () =>
    titleRequest().getByLabel("Root folder", { exact: true }).selectOption("/tv/override")
  )
  await step("TV request: season 1", () =>
    titleRequest().getByRole("switch", { name: "Season 1", exact: true }).click()
  )
  assert.equal(
    await titleRequest().getByRole("link", { name: "Change defaults", exact: true }).getAttribute("href"),
    `/connections?edit=${tvConnection.id}`,
    "TV settings link targets this connection's editor"
  )
  await step("TV scope: phone navigation viewport", () => page.setViewportSize({ width: 390, height: 844 }))
  await step("TV scope: close request popup", () =>
    titleRequest().getByRole("button", { name: "Close panel", exact: true }).click()
  )
  await step("TV scope: open phone navigation", () =>
    page.getByRole("button", { name: /^More(?:, needs attention)?$/ }).click()
  )
  await step("phone navigation: capture origin", () =>
    page.evaluate(() => {
      window.scrollTo(0, 0)
      document.querySelector(".reading-pane")?.scrollTo(0, 0)
    })
  )
  await capture(
    "v02-navigation-390",
    "Phone navigation drawer exposes the retained workspace screens and new request screens",
    undefined,
    false
  )
  await step("TV scope: Escape closes only navigation", () =>
    page.getByRole("dialog", { name: "Navigation", exact: true }).press("Escape")
  )
  await step("TV scope: phone navigation closed", () =>
    page.getByRole("dialog", { name: "Navigation", exact: true }).waitFor({ state: "hidden" })
  )
  await step("TV scope: reopen request popup", () => page.getByRole("button", { name: /^Request( options)?$/ }).click())
  await step("TV scope: select season 1", () => setSeason(1, true))
  await step("TV scope: restore profile override", () =>
    titleRequest().getByLabel("Quality profile", { exact: true }).selectOption("4")
  )
  await step("TV scope: restore root override", () =>
    titleRequest().getByLabel("Root folder", { exact: true }).selectOption("/tv/override")
  )
  assert.equal(
    await titleRequest().getByRole("switch", { name: "Season 1", exact: true }).getAttribute("aria-checked"),
    "true",
    "Reopening the popup accepts a new season selection"
  )
  await captureWidths(
    "tv-panel",
    "TV request popup offers finite season selection and All seasons, with independent request settings"
  )
  await step("TV request: submit finite season", () =>
    titleRequest().getByRole("button", { name: "Request missing episodes", exact: true }).click()
  )
  const tvSaved = await savedRequest()
  assert.equal((await apiJSON(`${origin}/api/requests/${tvSaved.id}`)).state, "accepted")
  const addedSeries = lastWrite("/sonarr/api/v3/series")
  assert.equal(addedSeries.qualityProfileId, 4)
  assert.equal(addedSeries.rootFolderPath, "/tv/override")
  assert.equal(addedSeries.monitored, true)
  assert.equal(addedSeries.monitorNewItems, "none")
  assert.deepEqual(
    addedSeries.seasons.filter(season => season.monitored).map(season => season.seasonNumber),
    [1]
  )
  assert.deepEqual(addedSeries.addOptions, {
    monitor: "skip",
    searchForMissingEpisodes: true,
    searchForCutoffUnmetEpisodes: false,
  })
  for (const viewport of [
    { width: 390, height: 844 },
    { width: 1440, height: 900 },
  ]) {
    await step(`accepted TV: viewport ${viewport.width}`, () => page.setViewportSize(viewport))
    const season = titleRequest().getByRole("switch", { name: "Season 2", exact: true })
    const all = titleRequest().getByRole("switch", { name: "All seasons", exact: true })
    await until(
      async () => (await season.isEnabled()) && (await all.isEnabled()),
      "Season choices usable after preview"
    )
    assert.equal(await season.isEnabled(), true, "Other seasons remain usable after acceptance")
    assert.equal(await all.isEnabled(), true, "All seasons remains usable after acceptance")
    await step("accepted TV: switch to All seasons", () =>
      titleRequest().getByRole("switch", { name: "All seasons", exact: true }).click()
    )
    await step("accepted TV: return to chosen seasons", () =>
      titleRequest().getByRole("switch", { name: "All seasons", exact: true }).click()
    )
    await step("accepted TV: extend season selection", () =>
      titleRequest().getByRole("switch", { name: "Season 2", exact: true }).click()
    )
    assert.equal(
      await titleRequest().getByRole("link", { name: "Change defaults", exact: true }).getAttribute("href"),
      `/connections?edit=${tvConnection.id}`,
      "Accepted TV requests keep the connection settings link"
    )
    await step("accepted TV: show season controls", () =>
      titleRequest()
        .locator(".season-picker")
        .evaluate(section => {
          section.scrollIntoView({ block: "start" })
          if (innerWidth <= 650) window.scrollBy(0, -78)
        })
    )
    await capture(
      `v02-post-accept-seasons-${viewport.width}`,
      "After Sonarr acceptance, seasons, All seasons and the Change defaults link remain usable in the title panel",
      undefined,
      false
    )
  }
  await step("TV existing request: All seasons", () =>
    titleRequest().getByRole("switch", { name: "All seasons", exact: true }).click()
  )
  await captureWidths("tv-popup-all", "All seasons selects every non-Specials season switch")
  await step("TV existing request: deselect season 1", () => setSeason(1, false))
  assert.equal(
    await titleRequest().getByRole("switch", { name: "All seasons", exact: true }).getAttribute("aria-checked"),
    "false"
  )
  assert.equal(
    await titleRequest().getByRole("switch", { name: "Season 2", exact: true }).getAttribute("aria-checked"),
    "true"
  )
  assert.equal(
    await titleRequest().getByRole("switch", { name: "Season 3", exact: true }).getAttribute("aria-checked"),
    "true"
  )
  await captureWidths(
    "tv-popup-all-minus-one",
    "Deselecting one season leaves the remaining season switches on and drops All seasons"
  )
  await step("TV existing request: retain only season 2", () => setSeason(3, false))
  await responseAfter(
    () => titleRequest().getByRole("button", { name: "Request missing episodes", exact: true }).click(),
    "/api/requests"
  )
  const selectedSaved = await savedRequest()
  assert.equal(selectedSaved.id, tvSaved.id, "Changing selected seasons updates the retained request")
  assert.equal(
    outboundCount(request => request.method === "POST" && request.path === "/sonarr/api/v3/series"),
    1,
    "Existing series is never added twice"
  )
  assert.deepEqual(
    lastWrite("/sonarr/api/v3/command"),
    { name: "EpisodeSearch", episodeIds: [201] },
    "Selected season searches only missing episodes outside the queue"
  )
  const selectedRecord = await apiJSON(`${origin}/api/requests/${tvSaved.id}`)
  assert.equal(selectedRecord.state, "accepted")
  assert.equal(selectedRecord.allSeasons, false)
  assert.deepEqual(selectedRecord.seasons, [1, 2])
  assert.equal(selectedRecord.qualityProfileId, 4)
  assert.equal(selectedRecord.rootFolderPath, "/tv/override")
  assert.equal(
    seriesEpisodes.find(episode => episode.id === 203).monitored,
    false,
    "A current unmonitored file remains unmonitored"
  )
  await step("TV request: All seasons", () =>
    titleRequest().getByRole("switch", { name: "All seasons", exact: true }).click()
  )
  await step("All seasons: phone viewport", () => page.setViewportSize({ width: 390, height: 844 }))
  await step("All seasons: capture origin", () =>
    page.evaluate(() => {
      window.scrollTo(0, 0)
      document.querySelector(".reading-pane")?.scrollTo(0, 0)
    })
  )
  await capture(
    "v02-all-seasons-390",
    "All seasons covers current and future seasons except specials, without a separate future toggle"
  )
  await responseAfter(
    () => titleRequest().getByRole("button", { name: "Request missing episodes", exact: true }).click(),
    "/api/requests"
  )
  const allSaved = await savedRequest()
  assert.equal(allSaved.id, tvSaved.id)
  assert.equal(
    outboundCount(request => request.method === "POST" && request.path === "/sonarr/api/v3/series"),
    1
  )
  assert.equal(requestedSeries.monitorNewItems, "all", "All seasons monitors future seasons")
  assert.deepEqual(
    requestedSeries.seasons.map(season => [season.seasonNumber, season.monitored]),
    [
      [0, false],
      [1, true],
      [2, true],
      [3, true],
    ],
    "All seasons monitors every current season except specials"
  )
  assert.deepEqual(lastWrite("/sonarr/api/v3/command"), { name: "EpisodeSearch", episodeIds: [201, 301] })
  assert.equal(seriesEpisodes.find(episode => episode.id === 203).monitored, false)
  await step("TV request: open saved record", () => allSaved.link.click())
  await step("TV request: title page URL", () => page.waitForURL(url => url.pathname.startsWith("/tv/")))
  await step("TV request: reload saved record", () => page.reload({ waitUntil: "domcontentloaded" }))
  await step("TV request: durable details", () => requestBlock().waitFor())
  await requestDetails().getByRole("heading", { name: "Signal lost", exact: true, level: 1 }).waitFor()
  const allRecord = await apiJSON(`${origin}/api/requests/${tvSaved.id}`)
  assert.equal(allRecord.state, "accepted")
  assert.equal(allRecord.allSeasons, true)
  assert.deepEqual(allRecord.seasons, [1, 2, 3])
  const { total, current, downloading } = allRecord.progress
  assert.deepEqual({ total, current, downloading }, { total: 5, current: 2, downloading: 1 })
  await step("requests: known download progress", () =>
    requestBlock()
      .getByRole("status")
      .filter({ hasText: /^Downloading$/ })
      .waitFor()
  )
  await captureWidths("title-request", "The title page shows the saved request block after reload")
  await step("requests: desktop active navigation viewport", () => page.setViewportSize({ width: 1440, height: 900 }))
  await navigate("Requests")
  const savedRequests = await apiJSON(`${origin}/api/requests`)
  await step("requests: TV grid entry", () =>
    page.getByRole("link", { name: "View request: Signal lost", exact: true }).waitFor()
  )
  assert.equal(
    await page
      .getByRole("navigation", { name: "Workspace navigation" })
      .getByRole("link", { name: "Requests", exact: true })
      .getAttribute("aria-current"),
    "page",
    "Requests stays selected in the sidebar"
  )
  assert.deepEqual(
    await page
      .getByRole("link", { name: /^View request:/ })
      .evaluateAll(cards => cards.map(card => card.getAttribute("aria-label"))),
    savedRequests.map(request => `View request: ${request.title}`),
    "Requests lists every saved card in API newest-first order"
  )
  assert.deepEqual(
    savedRequests.filter(request => ["Signal lost", "Moon"].includes(request.title)).map(request => request.title),
    ["Signal lost", "Moon"],
    "Movie and TV requests keep newest-first order"
  )
  await step("requests: open movie card", () =>
    page.getByRole("link", { name: "View request: Moon", exact: true }).click()
  )
  await step("requests: movie title page", () => page.waitForURL(url => url.pathname === "/movie/17431"))
  await step("requests: movie request block", () => requestBlock().waitFor())
  await step("requests: back to the grid", () => page.goBack())
  await step("requests: grid restored", () =>
    page.getByRole("link", { name: "View request: Moon", exact: true }).waitFor()
  )
  await step("requests: old request URL", () => page.goto(`${origin}/requests?requestId=${movieSaved.id}`))
  await step("requests: old request URL opens the title page", () =>
    page.waitForURL(
      url => url.pathname === "/movie/17431" && url.searchParams.get("connectionId") === movieConnection.id
    )
  )
  await step("requests: return to grid", () => navigate("Requests"))
  await captureWidths("grid", "Requests lists every saved request newest first as links to each title page")
  const movieDefaults = await apiJSON(`${origin}/api/requests/options?connectionId=${movieConnection.id}`)
  const tvDefaults = await apiJSON(`${origin}/api/requests/options?connectionId=${tvConnection.id}`)
  assert.deepEqual(movieDefaults.defaults, {
    qualityProfileId: 4,
    rootFolderPath: "/movies",
    minimumAvailability: "inCinemas",
  })
  assert.deepEqual(tvDefaults.defaults, { qualityProfileId: 7, rootFolderPath: "/tv" })
  passed(
    "movie and TV lookup, independent defaults and overrides, selected-season gap search, All current and future seasons, durable URL records and persistent newest-first full list through the real UI"
  )

  const activeConnections = await savedConnections()
  const readRows = [
    {
      ...allRecord,
      id: "read-tv",
      kind: "series",
      title: "Signal lost",
      posterUrl: `${upstreamOrigin}/posters/signal.svg`,
      createdAt: "2026-11-16T12:00:00Z",
      arrStatus: "imported",
      arrUrl: `${upstreamOrigin}/sonarr/series/signal-lost`,
      mediaServers: [
        {
          connectionId: activeConnections.find(item => item.kind === "silo").id,
          name: "Silo",
          kind: "silo",
          status: "matched",
          nativeUrl: `${upstreamOrigin}/silo/item/series-tvdb-1234`,
        },
        {
          connectionId: activeConnections.find(item => item.kind === "plex").id,
          name: "Plex",
          kind: "plex",
          status: "pending",
        },
      ],
    },
    {
      ...movieRecord,
      id: "read-movie",
      title: "Moon",
      posterUrl: `${upstreamOrigin}/posters/moon.svg`,
      createdAt: "2026-11-16T11:00:00Z",
      arrStatus: "imported",
      arrUrl: `${upstreamOrigin}/radarr/movie/moon-17431`,
      mediaServers: [
        {
          connectionId: activeConnections.find(item => item.kind === "silo").id,
          name: "Silo",
          kind: "silo",
          status: "confirmed",
          nativeUrl: `${upstreamOrigin}/silo/item/movie-tmdb-17431`,
        },
      ],
    },
    {
      ...movieRecord,
      id: "read-missing",
      posterUrl: undefined,
      arrUrl: undefined,
      arrStatus: undefined,
      mediaServers: undefined,
      title: "Arrival",
      movie: { ...movieRecord.movie, posterUrl: undefined, tmdbId: 329865, title: "Arrival" },
      tmdbId: 329865,
      createdAt: "2026-11-16T10:00:00Z",
    },
    {
      id: "read-artist",
      kind: "artist",
      title: "Mara Vale",
      artistMbid: "11111111-1111-4111-8111-111111111111",
      artist: {
        id: 41,
        foreignArtistId: "11111111-1111-4111-8111-111111111111",
        artistName: "Mara Vale",
        monitored: true,
      },
      connectionId: activeConnections.find(item => item.kind === "lidarr").id,
      ownerId: movieRecord.ownerId,
      qualityProfileId: 4,
      rootFolderPath: "/music",
      state: "accepted",
      problem: "",
      createdAt: "2026-11-16T09:00:00Z",
      updatedAt: "2026-11-16T09:00:00Z",
    },
    {
      id: "read-release",
      kind: "release",
      title: "Night signals",
      artistMbid: "11111111-1111-4111-8111-111111111111",
      releaseGroupId: "22222222-2222-4222-8222-222222222222",
      album: {
        id: 42,
        foreignAlbumId: "22222222-2222-4222-8222-222222222222",
        title: "Night signals",
        albumType: "Album",
        year: 2026,
        source: "lidarr",
      },
      connectionId: activeConnections.find(item => item.kind === "lidarr").id,
      ownerId: movieRecord.ownerId,
      qualityProfileId: 4,
      rootFolderPath: "/music",
      state: "accepted",
      problem: "",
      createdAt: "2026-11-16T08:00:00Z",
      updatedAt: "2026-11-16T08:00:00Z",
    },
  ]
  let readMode = "grid"
  Object.assign(readRows[0], {
    progressStatus: "confirmed",
    confirmedBy: "Silo",
    progressHistory: [
      { status: "requested", at: "2026-11-16T12:00:00Z" },
      { status: "imported", at: "2026-11-16T12:03:00Z" },
      { status: "confirmed", at: "2026-11-16T13:03:00Z" },
    ],
    progressCounts: { total: 3, aired: 2, unaired: 1, unknown: 0, imported: 2, confirmed: 2, downloading: 0 },
    progressProblems: [],
    ongoing: true,
  })
  let listReads = 0
  const readRoute = async route => {
    const request = route.request()
    const address = new URL(request.url())
    if (request.method() !== "GET") return route.fallback()
    if (address.pathname === "/api/requests") {
      listReads++
      return route.fulfill({
        status: readMode === "error" ? 500 : 200,
        contentType: "application/json",
        body: JSON.stringify(
          readMode === "error"
            ? { error: "Saved requests unavailable" }
            : readMode === "empty"
              ? []
              : readRows.map(row => ({
                  ...row,
                  mediaServers: row.mediaServers?.map(({ nativeUrl: _nativeUrl, ...server }) => server),
                }))
        ),
      })
    }
    if (address.pathname === "/api/requests/title" && address.searchParams.get("identity") === "tvdb:1234") {
      const { arrStatus, arrUrl, mediaServers } = readRows[0]
      return route.fulfill({
        contentType: "application/json",
        body: JSON.stringify({ arrStatus, arrUrl, mediaServers }),
      })
    }
    const row = readRows.find(item => address.pathname === `/api/requests/${item.id}`)
    return row ? route.fulfill({ contentType: "application/json", body: JSON.stringify(row) }) : route.fallback()
  }
  await step("request read fixture: install declared list/detail API", () =>
    context.route("**/api/requests**", readRoute)
  )
  await step("request read fixture: load full grid", () => page.reload({ waitUntil: "domcontentloaded" }))
  await step("request read fixture: all variants ready", () =>
    page.getByRole("link", { name: "View request: Night signals", exact: true }).waitFor()
  )
  assert.deepEqual(
    await page
      .getByRole("link", { name: /^View request:/ })
      .evaluateAll(cards => cards.map(card => card.getAttribute("aria-label"))),
    readRows.map(row => `View request: ${row.title}`),
    "Movie, TV, artist and release use the same ordered saved-card grid"
  )
  const readTVCard = page
    .locator("article")
    .filter({ has: page.getByRole("link", { name: "View request: Signal lost", exact: true }) })
  const readMovieCard = page
    .locator("article")
    .filter({ has: page.getByRole("link", { name: "View request: Moon", exact: true }) })
  await readTVCard.getByText(/Sources and links/).click()
  await readMovieCard.getByText(/Sources and links/).click()
  assert.match(await readTVCard.textContent(), /In library/)
  assert.match(await readMovieCard.textContent(), /Confirmed/)
  assert.equal(await readTVCard.getByRole("link", { name: "Open Silo", exact: true }).count(), 0)
  assert.equal(await readTVCard.getByText("Link unavailable").count(), 0, "Missing links add no repeated placeholders")
  assert.equal(
    await readMovieCard.getByRole("link", { name: "Open Radarr", exact: true }).getAttribute("href"),
    `${upstreamOrigin}/radarr/movie/moon-17431`
  )
  const missingCard = page
    .locator("article")
    .filter({ has: page.getByRole("link", { name: "View request: Arrival", exact: true }) })
  assert.equal(
    await missingCard.getByRole("link").count(),
    1,
    "Omitted links never come from the saved connection or a guessed title URL; only the card's own link remains"
  )
  assert.equal(
    await missingCard.locator(".poster-image").count(),
    0,
    "Omitted posters retain title art without an invented image URL"
  )
  await until(
    async () => await readTVCard.locator(".poster-image").evaluate(image => image.complete && image.naturalWidth > 0),
    "The API poster must load through the browser"
  )
  await captureWidths(
    "grid",
    "API-backed poster grid renders all saved variants in newest-first order with supplied service status and links"
  )
  await step("request read fixture: open TV card", () =>
    readTVCard.getByRole("link", { name: "View request: Signal lost", exact: true }).click()
  )
  await step("request read fixture: title page URL", () => page.waitForURL(url => url.pathname === "/tv/1234"))
  await step("request read fixture: request block", () => requestBlock().waitFor())
  assert.match(await requestBlock().getByRole("status").first().textContent(), /Confirmed on Silo/)
  assert.match(await requestBlock().textContent(), /2 of 3 requested episodes confirmed/)
  assert.match(await requestBlock().textContent(), /1 unaired/)
  assert.match(await requestBlock().textContent(), /Ongoing scope/)
  assert.deepEqual(
    await requestBlock().locator(".catalog-timeline strong").allTextContents(),
    ["Requested", "Imported", "Confirmed"],
    "Unobserved search and download phases are not fabricated"
  )
  const currentStatus = requestDetails().locator("section.detail-section", {
    has: page.getByRole("heading", { name: "Current status", exact: true }),
  })
  assert.equal(
    await currentStatus.getByRole("link", { name: "Open Silo", exact: true }).getAttribute("href"),
    `${upstreamOrigin}/silo/item/series-tvdb-1234`
  )
  assert.equal(
    await currentStatus.getByRole("link", { name: "Open Plex", exact: true }).count(),
    0,
    "A server status without its optional URL is not linked"
  )
  await captureWidths("card-detail", "A saved card opens its title page with the request block from the saved record")
  await step("request read fixture: back to grid", () => page.goBack())
  await step("request read fixture: grid restored", () =>
    page.getByRole("link", { name: "View request: Night signals", exact: true }).waitFor()
  )
  assert.equal(await page.getByRole("link", { name: /^View request:/ }).count(), readRows.length)
  readMode = "empty"
  await step("request read fixture: empty owner list", () => page.reload({ waitUntil: "domcontentloaded" }))
  await step("request read fixture: empty search entry", () =>
    page.getByRole("link", { name: "Search for a movie or TV series", exact: true }).waitFor()
  )
  assert.equal(await page.getByRole("link", { name: /^View request:/ }).count(), 0)
  assert.doesNotMatch(await page.locator("main").textContent(), /—/)
  await captureWidths("empty", "An owner with no saved requests gets a readable product empty state and Search entry")
  readMode = "error"
  await step("request read fixture: list failure", () => page.reload({ waitUntil: "domcontentloaded" }))
  await step("request read fixture: retry available", () =>
    page.getByRole("button", { name: "Try again", exact: true }).waitFor()
  )
  assert.equal(await page.getByRole("link", { name: /^View request:/ }).count(), 0)
  await captureWidths("list-error", "List failure is retryable and never presented as an empty owner history")
  const readsBeforeRetry = listReads
  readMode = "grid"
  await step("request read fixture: retry recovered list", () =>
    page.getByRole("button", { name: "Try again", exact: true }).click()
  )
  await step("request read fixture: recovered rows", () =>
    page.getByRole("link", { name: "View request: Night signals", exact: true }).waitFor()
  )
  assert.equal(listReads, readsBeforeRetry + 1)
  await step("request read fixture: restore real request API", () => context.unroute("**/api/requests**", readRoute))
  passed(
    "saved read API poster cards, mixed kinds, supplied arr and media-server evidence, omitted metadata, title page request block, empty history and retry recovery"
  )

  const availabilityRoute = async route => {
    const upstreamResponse = await route.fetch()
    const rows = await upstreamResponse.json()
    const address = new URL(route.request().url())
    if (address.searchParams.get("connectionId") !== tvConnection.id)
      return route.fulfill({ response: upstreamResponse })
    rows[0].seasons = rows[0].seasons.map(season => ({
      ...season,
      ...(season.seasonNumber === 0
        ? { statistics: { episodeFileCount: 0, episodeCount: 0 } }
        : season.seasonNumber === 1
          ? { statistics: { episodeFileCount: 8, episodeCount: 10 } }
          : season.seasonNumber === 2
            ? { statistics: { episodeFileCount: 0, episodeCount: 6 } }
            : {}),
    }))
    return route.fulfill({ response: upstreamResponse, json: rows })
  }
  await step("availability fixture: install Sonarr read values", () =>
    context.route("**/api/requests/search?**", availabilityRoute)
  )
  await navigate("Search")
  await searchTitles("season availability")
  await openTitle("View TV: Signal lost")
  await step("availability: zero counts stay explicit", () =>
    titleRequest().getByText("0 / 0", { exact: true }).waitFor()
  )
  await step("availability: incomplete season", () => titleRequest().getByText("8 / 10", { exact: true }).waitFor())
  await step("availability: missing season", () => titleRequest().getByText("0 / 6", { exact: true }).waitFor())
  assert.equal(
    await titleRequest().getByTitle("Availability unknown", { exact: true }).count(),
    1,
    "Only the season with omitted statistics stays unknown"
  )
  for (const viewport of [
    { width: 390, height: 844 },
    { width: 1440, height: 900 },
  ]) {
    await step(`availability: viewport ${viewport.width}`, () => page.setViewportSize(viewport))
    await step("availability: reveal seasons", () =>
      titleRequest()
        .locator(".season-picker")
        .evaluate(section => {
          section.scrollIntoView({ block: "start" })
          if (innerWidth <= 650) window.scrollBy(0, -78)
        })
    )
    await capture(
      `v02-availability-${viewport.width}`,
      "TV season picker renders supplied complete, partial and zero availability counts without inventing omitted statistics",
      undefined,
      false
    )
  }
  await closeTitle()
  await step("availability fixture: restore real lookup API", () =>
    context.unroute("**/api/requests/search?**", availabilityRoute)
  )
  passed("TV availability renders explicit zero and partial counts while omitted season statistics remain unknown")

  await step("viewport: search failures phone", () => page.setViewportSize({ width: 390, height: 844 }))
  await navigate("Search")
  await searchTitles("empty")
  assert.equal(
    await page
      .getByRole("region", { name: "Movies", exact: true })
      .getByRole("link", { name: /^View movie:/ })
      .count(),
    0,
    "Empty arr lookup renders no movie results"
  )
  assert.equal(
    await page
      .getByRole("region", { name: "TV", exact: true })
      .getByRole("link", { name: /^View TV:/ })
      .count(),
    0,
    "Empty arr lookup renders no TV results"
  )
  await capture("movie-empty-phone", "Empty movie lookup remains empty alongside the TV group")
  movieLookupMode = "failed"
  await searchTitles("unavailable")
  await step("movie lookup: failure", () =>
    page.getByRole("region", { name: "Movies", exact: true }).getByRole("alert").waitFor()
  )
  await step("movie lookup: upstream failure detail", () =>
    page
      .getByRole("region", { name: "Movies", exact: true })
      .getByText(/Radarr returned HTTP 503/)
      .waitFor()
  )
  await capture("movie-lookup-failed-phone", "Radarr failure is visible without a TMDB fallback")
  movieLookupMode = "ok"
  await page.setViewportSize({ width: 390, height: 844 })
  await navigate("Search")
  await searchTitles("Arrival")
  await openTitle("View movie: Arrival")
  await titleRequest().getByLabel("Quality profile", { exact: true }).selectOption("7")
  await titleRequest().getByLabel("Root folder", { exact: true }).selectOption("/movies/override")
  await capture(
    "t6-movie-settings-390",
    "Phone movie request has usable per-request profile and folder settings",
    titleRequest()
  )
  await titleRequest().getByRole("button", { name: "Request movie", exact: true }).click()
  const phoneMovie = await savedRequest()
  await phoneMovie.link.click()
  await page.waitForURL(
    url => url.pathname.startsWith("/movie/") && url.searchParams.get("requestId") === phoneMovie.id
  )
  await page.reload({ waitUntil: "domcontentloaded" })
  await requestBlock().waitFor()
  await requestDetails().getByRole("heading", { name: "Arrival", exact: true, level: 1 }).waitFor()
  const phoneRecord = await apiJSON(`${origin}/api/requests/${phoneMovie.id}`)
  assert.equal(phoneRecord.state, "accepted")
  assert.equal(phoneRecord.qualityProfileId, 7)
  assert.equal(phoneRecord.rootFolderPath, "/movies/override")
  await capture(
    "t6-movie-reloaded-390",
    "Phone movie request survives navigation and reload with its saved settings",
    requestDetails()
  )
  passed("Movie journey at 390px includes settings, submission and reload")
  await navigate("Search")
  movieLookupMode = "failed"
  await searchTitles("unavailable")
  await step("movie lookup: failure before retry", () =>
    page.getByRole("region", { name: "Movies", exact: true }).getByRole("alert").waitFor()
  )
  movieLookupMode = "ok"
  const lookupAttempts = outboundCount(request => request.path === "/radarr/api/v3/movie/lookup")
  await step("movie lookup: retry unchanged title", () =>
    page.getByRole("button", { name: "Search", exact: true }).click()
  )
  await step("movie lookup: recovered same title", () =>
    page.getByRole("link", { name: "View movie: Moon", exact: true }).waitFor()
  )
  assert.equal(
    outboundCount(request => request.path === "/radarr/api/v3/movie/lookup"),
    lookupAttempts + 1
  )
  await capture("movie-lookup-recovered-phone", "The unchanged query can be searched again after Radarr recovers")
  movieLookupMode = "reject"
  await searchTitles("Rejected movie")
  await openTitle("View movie: Rejected movie")
  await step("movie request: rejected submit", () =>
    titleRequest().getByRole("button", { name: "Request movie", exact: true }).click()
  )
  await step("movie request: rejection retained", () =>
    titleRequest().getByRole("alert").filter({ hasText: "Quality profile does not exist" }).waitFor()
  )
  await capture("movie-rejection-phone", "Radarr validation remains visible in the request popup")
  const rejectedSaved = await savedRequest()
  assert.equal((await apiJSON(`${origin}/api/requests/${rejectedSaved.id}`)).state, "failed")
  await step("movie history: open rejected request", () => rejectedSaved.link.click())
  await step("movie history: rejected title page", () => page.waitForURL(url => url.pathname === "/movie/999"))
  await step("movie failure: retained request", () => requestBlock().waitFor())
  assert.equal(await requestBlock().getByRole("alert").count(), 1, "Retained failure appears once")
  assert.match(await requestBlock().textContent(), /ProfileHD/, "Profile 4 is named from Radarr")
  assert.match(await requestBlock().textContent(), /\/movies/)
  assert.equal(
    await requestBlock().locator(".catalog-timeline li").count(),
    1,
    "A rejected request records only its saved intent"
  )
  await capture(
    "movie-failed-record-phone",
    "A failed request retains kind, external ID, settings, owner, time and timeline without inventing title metadata"
  )
  await step("movie history: back to the title page", () => page.goBack())
  await step("movie history: reopen rejected request", () =>
    page.getByRole("button", { name: /^Request( options)?$/ }).click()
  )
  await step("movie history: title page restored", () =>
    titleRequest().getByRole("alert").filter({ hasText: "Quality profile does not exist" }).waitFor()
  )
  assert.equal(new URL(page.url()).pathname, "/movie/999")
  await step("movie history: close rejected request popup", () =>
    titleRequest().getByRole("button", { name: "Close panel", exact: true }).click()
  )
  await step("movie history: back to Search", () => page.goBack())
  await step("movie history: Search results restored", () =>
    page.getByRole("link", { name: "View movie: Rejected movie", exact: true }).waitFor()
  )
  assert.equal(new URL(page.url()).pathname, "/search")
  movieLookupMode = "ok"
  passed("empty lookup, arr outage, retry of an unchanged query and retained rejection through Search")

  collectionJourney = true
  await step("collection: open title", () =>
    page.goto(`${origin}/movie/81001?connectionId=${movieConnection.id}`, { waitUntil: "domcontentloaded" })
  )
  await page.getByText("Part of Star Wars Collection", { exact: true }).waitFor()
  collectionUnavailable = true
  await page.getByRole("button", { name: /^Request( options)?$/ }).click()
  await titleRequest()
    .getByRole("radio", { name: /^Star Wars Collection/ })
    .check()
  await titleRequest()
    .getByText("TMDB collection unavailable. Choose this movie or try again later.", { exact: true })
    .waitFor()
  assert.equal(
    await titleRequest().getByRole("button", { name: "Collection unavailable", exact: true }).isDisabled(),
    true
  )
  assert.equal(await titleRequest().getByText("Choose settings before requesting.", { exact: true }).count(), 0)
  await captureWidths(
    "collection-unavailable",
    "Unavailable collection explains the TMDB failure, keeps settings and offers This movie"
  )
  await titleRequest().getByRole("radio", { name: "This movie", exact: true }).check()
  assert.equal(await titleRequest().getByRole("button", { name: "Request movie", exact: true }).isEnabled(), true)
  await titleRequest().getByRole("button", { name: "Close panel", exact: true }).click()
  collectionUnavailable = false
  await page.getByRole("button", { name: /^Request( options)?$/ }).click()
  await titleRequest()
    .getByRole("radio", { name: /^Star Wars Collection(?: · 3 movies)?$/ })
    .check()
  await titleRequest().getByRole("button", { name: "Request 2 movies and monitor collection", exact: true }).waitFor()
  assert.equal(await titleRequest().getByRole("listitem").count(), 3)
  assert.deepEqual(
    await titleRequest()
      .locator(".collection-parts ol")
      .evaluate(list => {
        const style = getComputedStyle(list)
        return { maxHeight: style.maxHeight, overflowY: style.overflowY }
      }),
    { maxHeight: "none", overflowY: "visible" }
  )
  await captureWidths(
    "collection-before",
    "Collection choice lists three movies in release order, marks the managed one and keeps request settings visible"
  )
  const collectionStart = requests.length
  await titleRequest().getByRole("button", { name: "Request 2 movies and monitor collection", exact: true }).click()
  await titleRequest()
    .getByText("Radarr is monitoring this collection and will add future movies.", { exact: true })
    .waitFor()
  const completedCollection = titleRequest().getByRole("button", { name: "Collection monitored", exact: true })
  await completedCollection.waitFor()
  assert.equal(await completedCollection.isDisabled(), true)
  assert.equal(await titleRequest().getByLabel("Quality profile", { exact: true }).isDisabled(), true)
  const collectionWrites = requests
    .slice(collectionStart)
    .filter(
      request =>
        ["POST", "PUT"].includes(request.method) &&
        ["/radarr/api/v3/movie", "/radarr/api/v3/collection"].includes(request.path)
    )
  assert.deepEqual(
    collectionWrites.map(request => `${request.method} ${request.path}`),
    ["POST /radarr/api/v3/movie", "POST /radarr/api/v3/movie", "PUT /radarr/api/v3/collection"]
  )
  const collectionRecords = (await apiJSON(`${origin}/api/requests`)).filter(record =>
    [81001, 81002, 81003].includes(record.tmdbId)
  )
  assert.equal(collectionRecords.length, 2)
  assert.ok(collectionRecords.every(record => record.state === "accepted"))
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
    await titleRequest()
      .getByRole("region", { name: "Collection request results", exact: true })
      .scrollIntoViewIfNeeded()
    await capture(
      `v02-collection-after-${width}`,
      "Both movie requests are accepted and Radarr collection monitoring is confirmed in the dialog"
    )
  }
  await titleRequest().getByRole("button", { name: "Close panel", exact: true }).click()
  collectionJourney = false
  passed(
    "whole TMDB collection requested, managed part skipped, monitoring updated after both adds; unavailable collection keeps single-movie submission available"
  )

  await navigate("Account")
  await step("deep link: sign out", () =>
    page.locator(".account").getByRole("button", { name: "Sign out", exact: true }).click({ timeout: WAIT_MS })
  )
  await step("deep link: open Discord destination", () =>
    page.goto(`${origin}/mismatches?from=discord#review`, { waitUntil: "domcontentloaded", timeout: WAIT_MS })
  )
  await step("deep link: wait for sign-in", () =>
    page.getByRole("heading", { name: "Sign in", exact: true }).waitFor({ timeout: WAIT_MS })
  )
  await step("deep link: fill username", () =>
    page.getByLabel("Username", { exact: true }).fill(username, { timeout: WAIT_MS })
  )
  await step("deep link: fill password", () =>
    page.getByLabel("Password", { exact: true }).fill(password, { timeout: WAIT_MS })
  )
  await step("deep link: sign in", () =>
    page.getByRole("button", { name: "Sign in", exact: true }).click({ timeout: WAIT_MS })
  )
  await step("deep link: return to Mismatches", () =>
    page.getByRole("heading", { name: "Mismatches", exact: true }).waitFor({ timeout: WAIT_MS })
  )
  assert.equal(new URL(page.url()).pathname, "/mismatches")
  assert.equal(new URL(page.url()).search, "?from=discord")
  assert.equal(new URL(page.url()).hash, "#review")
  for (const [device, viewport] of [
    ["phone", { width: 390, height: 844 }],
    ["desktop", { width: 1440, height: 900 }],
  ]) {
    await step(`deep link viewport: ${device}`, () => page.setViewportSize(viewport))
    await capture(
      `23-deep-link-return-${device}`,
      "Signing in from the Discord link returns to Mismatches with its query and fragment"
    )
    await navigate("Connections")
    await step("long page: scroll to bottom", () =>
      page.evaluate(() => {
        const pane = document.querySelector(".reading-pane")
        pane?.scrollTo(0, pane.scrollHeight)
        window.scrollTo(0, document.documentElement.scrollHeight)
      })
    )
    await capture(`24-long-page-${device}`, "Long Connections page retains its navigation and readable rows")
    if (device === "desktop") {
      const sidebar = page.locator(".sidebar")
      const bounds = await sidebar.boundingBox()
      assert.ok(
        bounds && bounds.y <= 0 && Math.ceil(bounds.y + bounds.height) >= viewport.height,
        `Desktop sidebar covers the viewport after scrolling the long page: ${JSON.stringify(bounds)}`
      )
      const target = path.join(evidence, "25-long-page-bottom-desktop.png")
      await page.screenshot({ path: target, fullPage: false, timeout: WAIT_MS })
      captures.push({
        path: target,
        viewport,
        expected: "Sidebar background and navigation fill the scrolled desktop viewport",
      })
    }
    await navigate("Mismatches")
  }
  await step("viewport: 390x844", () => page.setViewportSize({ width: 390, height: 844 }))
  passed("sign-in preserves a Discord deep link and navigation covers long pages at both widths")

  await navigate("Activity")
  const filter = async (label, value, key) => {
    phase(`activity filter: ${label}=${value || "all"}`)
    const result = page.waitForResponse(
      response => {
        const address = new URL(response.url())
        return address.pathname === "/api/ui/activity" && address.searchParams.get(key) === value
      },
      { timeout: WAIT_MS }
    )
    result.catch(() => {})
    await step(`select: ${label}`, () =>
      page.getByLabel(label, { exact: true }).selectOption(value, { timeout: WAIT_MS })
    )
    assert.equal((await result).status(), 200)
    await step("wait for: Loading... hidden", () =>
      page.getByText("Loading...", { exact: true }).first().waitFor({ timeout: WAIT_MS, state: "hidden" })
    )
  }
  await filter("Arr", "Sonarr", "arr")
  assert.equal(await bounded("read browser state", () => page.locator(".activityrow").count()), 3)
  await filter("Arr", "", "arr")
  const connections = await savedConnections()
  const silo = connections.find(connection => connection.name === "Silo")
  const plex = connections.find(connection => connection.name === "Plex Music")
  await filter("Server", plex.id, "server")
  assert.equal(await bounded("read browser state", () => page.locator(".activityrow").count()), 1)
  await filter("Server", "", "server")
  for (const state of [
    "Waiting",
    "Held",
    "Sent",
    "Sent to new location",
    "Left to Silo's daily scan",
    "Confirmed",
    "Retried",
    "Mismatch",
  ]) {
    await filter("State", state, "state")
    assert.ok(
      (await bounded("read browser state", () => page.locator(".activityrow").count())) > 0,
      `Filter ${state} has its recorded rows`
    )
    const labels = await bounded("read browser state", () => page.locator(".activityrow .badge").allTextContents())
    assert.ok(labels.every(label => label === state))
  }
  await filter("Arr", "Music imports", "arr")
  await step("wait for: No events match these filters.", () =>
    page.getByText("No events match these filters.", { exact: true }).waitFor({ timeout: WAIT_MS })
  )
  await capture("08-empty-filter-phone", "An unmatched arr and state combination shows a truthful empty state")
  await filter("Arr", "", "arr")
  await filter("State", "", "state")
  const eventButton = page.getByRole("button", { name: "Event log for The Bear", exact: true })
  await step("Activity: open The Bear event log", () => eventButton.click({ timeout: WAIT_MS }))
  await step("wait for: The Bear", () =>
    page
      .getByRole("dialog", { name: "Event log", exact: true })
      .getByRole("heading", { name: "The Bear", exact: true })
      .waitFor({ timeout: WAIT_MS })
  )
  await capture("09-event-log-phone", "Per-title timeline in a phone panel")
  await step("dialog: press Escape", () => page.keyboard.press("Escape"))
  assert.equal(
    await step("event log: verify focus restoration", () =>
      eventButton.evaluate(element => document.activeElement === element)
    ),
    true
  )
  await step("click: Refresh receipt for Random Access Memories", () =>
    page
      .getByRole("button", { name: "Refresh receipt for Random Access Memories", exact: true })
      .click({ timeout: WAIT_MS })
  )
  await step("wait for: Lidarr reports the import through its webhook", () =>
    page
      .getByRole("dialog", { name: "Refresh receipt", exact: true })
      .getByText(/Lidarr reports the import through its webhook/)
      .waitFor({ timeout: WAIT_MS })
  )
  const musicReceipt = page
    .getByRole("dialog", { name: "Refresh receipt", exact: true })
    .locator(".timeline li")
    .filter({ has: page.getByRole("heading", { name: "Refresh sent", exact: true }) })
  await step("Lidarr: sent receipt is visible", () => musicReceipt.waitFor({ timeout: WAIT_MS }))
  const musicActivity = initial.items.find(row => row.sourceKind === "lidarr")
  const musicTimeline = await apiJSON(`${origin}/api/activity/${musicActivity.id}/events`)
  const sentReceipt = musicTimeline.events.find(event => event.state === "Refresh sent")
  assert.ok(
    sentReceipt && Date.parse(sentReceipt.occurredAt) > Date.parse(musicActivity.occurredAt),
    "Music timeline records the actual send time after the arr event"
  )
  assert.equal(await musicReceipt.locator("time").getAttribute("datetime"), sentReceipt.occurredAt)
  await capture("10-lidarr-receipt-phone", "Lidarr displays its sent receipt without confirmation or history claims")
  await step("dialog: press Escape", () => page.keyboard.press("Escape"))
  passed("arr, server and all state filters, empty result, event log and Lidarr receipt")

  artistVariant = "off"
  await fixture("plex-outage")
  await navigate("Media servers")
  const siloCard = page.locator(".servercard").filter({ has: page.getByRole("heading", { name: "Silo", exact: true }) })
  const plexCard = page
    .locator(".servercard")
    .filter({ has: page.getByRole("heading", { name: "Plex Music", exact: true }) })
  assert.equal(
    await bounded("read browser state", () =>
      plexCard.getByRole("button", { name: "Send held refreshes now", exact: true }).isDisabled()
    ),
    true
  )
  const unhealthy = await api("post", `${origin}/api/servers/${plex.id}/send-held`)
  assert.equal(unhealthy.status(), 409)
  await fixture("quiet-held", "/server/library/Movies/Manual Held Proof")
  await step("Media servers: reload quiet-held fixture", () =>
    page.reload({ waitUntil: "domcontentloaded", timeout: WAIT_MS })
  )
  await step("wait for: Media servers", () =>
    page.getByRole("heading", { name: "Media servers", exact: true }).waitFor({ timeout: WAIT_MS })
  )
  const send = siloCard.getByRole("button", { name: /Send held refreshes now|Sending/ })
  await until(() => send.isEnabled(), "Quiet healthy held work must be available to send")
  const beforeHeld = scans().length
  scanDelay = 1500
  const sent = page.waitForResponse(
    response =>
      new URL(response.url()).pathname === `/api/servers/${silo.id}/send-held` &&
      response.request().method() === "POST",
    { timeout: WAIT_MS }
  )
  sent.catch(() => {})
  await step("Media servers: send held refreshes", () => send.click({ timeout: WAIT_MS }))
  await until(() => scans().length > beforeHeld, "Send held must reach the native Silo scan endpoint")
  assert.equal(await bounded("read browser state", () => send.isDisabled()), true)
  await capture("11-held-send-pending-phone", "Held send is disabled while the real upstream request is pending")
  assert.equal((await sent).status(), 202)
  scanDelay = 0
  assert.equal(scans().length, beforeHeld + 1)
  assert.equal(JSON.parse(scans().at(-1).body).path, "/server/library/Movies/Manual Held Proof")
  // A health check every 30 s wakes dispatch, which sends due held work by itself. When it wins
  // the race, Send held finds the folder in flight and the held row stays until that send lands.
  await until(
    async () => (await apiJSON(`${origin}/api/servers`)).items.find(item => item.id === silo.id).readyCount === 0,
    "Sent held work must leave no ready folder"
  )
  passed("healthy held send performs one targeted refresh; unhealthy UI and backend refuse sending")

  await navigate("Mismatches")
  const dune = page
    .locator(".mismatch")
    .filter({ has: page.getByRole("heading", { name: "Dune: Part Two", exact: true }) })
  await step("click: Event log", () =>
    dune.getByRole("button", { name: "Event log", exact: true }).click({ timeout: WAIT_MS })
  )
  await step("wait for: Dune: Part Two", () =>
    page
      .getByRole("dialog", { name: "Event log", exact: true })
      .getByRole("heading", { name: "Dune: Part Two", exact: true })
      .waitFor({ timeout: WAIT_MS })
  )
  await capture("12-mismatch-event-log-phone", "Mismatch event log belongs to the selected title")
  await step("dialog: press Escape", () => page.keyboard.press("Escape"))
  await step("click: Refresh now", () =>
    dune.getByRole("button", { name: "Refresh now", exact: true }).click({ timeout: WAIT_MS })
  )
  scanStatus = 403
  const rejected = await responseAfter(
    () =>
      page.getByRole("dialog").getByRole("button", { name: "Refresh now", exact: true }).click({ timeout: WAIT_MS }),
    `/api/mismatches/${(await apiJSON(`${origin}/api/mismatches`)).items.find(item => item.title === "Dune: Part Two").id}/refresh`
  )
  assert.equal(rejected.status(), 502)
  await step("wait for: alert", () => page.getByRole("dialog").getByRole("alert").waitFor({ timeout: WAIT_MS }))
  assert.equal(
    await page.getByRole("alert").count(),
    1,
    "Refresh failure feedback appears once while the dialog is open"
  )
  await capture("13-targeted-refresh-error-phone", "A rejected native refresh shows an error and retains the mismatch")
  const retained = await apiJSON(`${origin}/api/mismatches`)
  assert.ok(retained.items.some(item => item.title === "Dune: Part Two"))
  scanStatus = 202
  const beforeRefresh = scans().length
  const refreshed = await responseAfter(
    () =>
      page.getByRole("dialog").getByRole("button", { name: "Refresh now", exact: true }).click({ timeout: WAIT_MS }),
    `/api/mismatches/${retained.items.find(item => item.title === "Dune: Part Two").id}/refresh`
  )
  assert.equal(refreshed.status(), 202)
  await step("wait for: dialog hidden", () => page.getByRole("dialog").waitFor({ timeout: WAIT_MS, state: "hidden" }))
  assert.equal(scans().length, beforeRefresh + 1)
  assert.equal(JSON.parse(scans().at(-1).body).path, "/server/library/Movies/Dune Part Two")
  const beforeCompareScan = scans().length
  const beforeCatalog = outboundCount(request => request.path === "/silo/api/v2/catalog")
  const compare = await responseAfter(
    () => page.getByRole("button", { name: "Check now", exact: true }).click({ timeout: WAIT_MS }),
    "/api/compare"
  )
  assert.equal(compare.status(), 202)
  await until(
    () => outboundCount(request => request.path === "/silo/api/v2/catalog") > beforeCatalog,
    "Check now must read the selected native catalog"
  )
  await until(
    async () => (await apiJSON(`${origin}/api/mismatches`)).lastCompare !== null,
    "Compare completion must be stored"
  )
  assert.equal(scans().length, beforeCompareScan, "Check now must not issue refreshes")
  assert.ok(requests.some(request => request.path === "/radarr/api/v3/movie"))
  passed("mismatch event log, fatal refresh error recovery, one-title targeted refresh and read-only Check now")

  await retainRequestConnection({ page, navigate, capture, until, upstreamOrigin })
  passed("Request popup switches Radarr and keeps its choice across saving and Back")

  await navigate("Connections")
  phase("connections: verify saved tests and failure preservation")
  for (const name of ["Silo", "Radarr", "Sonarr", "Music imports", "Discord"]) {
    const connection = (await savedConnections()).find(item => item.name === name)
    // The 30 s health check may deliver an outage or mismatch notice meanwhile; only another post is a Test's.
    const testPost = request =>
      request.path === "/discord/api/webhooks/fixture/token" &&
      request.method === "POST" &&
      !/^(Media server (down|recovered): |Mismatch: |\d+ mismatches\n)/.test(
        JSON.parse(request.body || "{}").content ?? ""
      )
    const discordBefore = outboundCount(testPost)
    const tested = await responseAfter(
      () => page.getByRole("button", { name: `Test ${name}`, exact: true }).click({ timeout: WAIT_MS }),
      `/api/connections/${connection.id}/test`
    )
    assert.equal(tested.status(), 200)
    if (name === "Discord")
      assert.equal(outboundCount(testPost), discordBefore, "Discord Test must never post a message")
  }
  const beforeFailure = (await savedConnections()).find(item => item.id === plex.id)
  const failedTest = await responseAfter(
    () => page.getByRole("button", { name: "Test Plex Music", exact: true }).click({ timeout: WAIT_MS }),
    `/api/connections/${plex.id}/test`
  )
  assert.equal(failedTest.status(), 502)
  await step("wait for: alert", () =>
    page
      .locator(".connectionrow")
      .filter({ has: page.getByRole("button", { name: "Test Plex Music", exact: true }) })
      .getByRole("alert")
      .waitFor({ timeout: WAIT_MS })
  )
  await capture("14-connection-test-error-phone", "A real upstream outage displays a failed connection test")
  const afterFailure = (await savedConnections()).find(item => item.id === plex.id)
  for (const field of ["name", "url", "kind", "profileId", "pathMapping", "libraries", "selectedLibraries"])
    assert.deepEqual(afterFailure[field], beforeFailure[field])
  passed(
    "all saved connection kinds test against upstream APIs; failure preserves saved settings and Discord Test never posts"
  )

  async function addBase(kind, name, endpoint) {
    phase(`connections: add ${kind} named ${name}`)
    await step("click: Add connection", () =>
      page.getByRole("button", { name: "Add connection", exact: true }).click({ timeout: WAIT_MS })
    )
    const dialog = page.getByRole("dialog")
    await step("select: Kind", () =>
      dialog.getByLabel("Kind", { exact: true }).selectOption(kind, { timeout: WAIT_MS })
    )
    await step("fill: Name", () => dialog.getByLabel("Name", { exact: true }).fill(name, { timeout: WAIT_MS }))
    if (kind === "discord")
      await step("fill: Discord webhook URL", () =>
        dialog
          .getByLabel("Discord webhook URL", { exact: true })
          .fill(`${upstreamOrigin}/discord/api/webhooks/created/token`, { timeout: WAIT_MS })
      )
    else
      await step("fill: URL", () =>
        dialog.getByLabel("URL", { exact: true }).fill(`${upstreamOrigin}${endpoint}`, { timeout: WAIT_MS })
      )
    if (!["plex", "discord"].includes(kind))
      await step("fill: connection credential", () =>
        dialog
          .getByLabel(kind === "silo" ? "Silo API key" : "API key", { exact: true })
          .fill(`fixture-created-${kind}-secret`, { timeout: WAIT_MS })
      )
    if (kind === "silo") {
      await step("click: Load profiles", () =>
        dialog.getByRole("button", { name: "Load profiles", exact: true }).click()
      )
      await step("select: Silo profile", () =>
        dialog.getByRole("combobox", { name: "Silo profile", exact: true }).selectOption("admin-profile")
      )
    }
    if (["radarr", "sonarr", "lidarr"].includes(kind)) {
      await step("fill: Webhook username", () =>
        dialog
          .getByLabel("Webhook username", { exact: true })
          .fill("fixture-created-webhook-user", { timeout: WAIT_MS })
      )
      await step("fill: Webhook password", () =>
        dialog
          .getByLabel("Webhook password", { exact: true })
          .fill("fixture-created-webhook-password", { timeout: WAIT_MS })
      )
    }
    return dialog
  }
  async function saveNew(name, dialog) {
    phase(`connections: save and reopen ${name}`)
    const saved = await responseAfter(
      () => dialog.getByRole("button", { name: "Save connection", exact: true }).click({ timeout: WAIT_MS }),
      "/api/connections"
    )
    assert.equal(saved.status(), 201)
    await step("wait for: dialog hidden", () => page.getByRole("dialog").waitFor({ timeout: WAIT_MS, state: "hidden" }))
    await step(`wait for: Edit ${name}`, () =>
      page.getByRole("button", { name: `Edit ${name}`, exact: true }).waitFor({ timeout: WAIT_MS })
    )
    const data = (await savedConnections()).find(connection => connection.name === name)
    if (!data) throw new Error(`Connection ${name} was acknowledged but is absent from persisted state`)
    assert.equal((await content()).includes("fixture-created-"), false, "Created secrets never appear in the DOM")
    return data
  }
  const observer = await newPage("observer")
  phase("observer: goto DOMContentLoaded")
  await step("observer: navigate DOMContentLoaded", () =>
    observer.goto(`${origin}/activity`, { waitUntil: "domcontentloaded", timeout: WAIT_MS })
  )
  phase("observer: wait for SSE connection")
  await step("wait for: Live updates connected", () =>
    observer.getByText("Live updates connected", { exact: true }).waitFor({ timeout: WAIT_MS })
  )
  phase("observer: wait for Activity heading")
  await step("wait for: Activity", () =>
    observer.getByRole("heading", { name: "Activity", exact: true }).waitFor({ timeout: WAIT_MS })
  )
  const scansBeforeAdd = scans().length
  const problemEditor = await addBase("silo", "Silo problem proof", "/silo-problem")
  assert.equal(
    (
      await responseAfter(
        () => problemEditor.getByRole("button", { name: "Next: select libraries", exact: true }).click(),
        "/api/connections/libraries"
      )
    ).status(),
    502
  )
  const problemText = "GET /api/v2/libraries: 404 Profile not found"
  await until(
    () =>
      problemEditor
        .getByRole("alert")
        .textContent()
        .then(text => text === problemText),
    "Silo problem detail reaches Add connection"
  )
  await captureDialogTop(
    "silo-problem-error-phone",
    "Add connection names the failing endpoint, HTTP status and Silo detail"
  )
  assert.ok(
    appLog.split("\n").some(line => {
      try {
        const entry = JSON.parse(line)
        return entry.message === "Connection activity" && entry.ok === false && entry.error === problemText
      } catch {
        return false
      }
    }),
    "The failed connection activity records the same problem"
  )
  await step("fill: working Silo URL", () =>
    problemEditor.getByLabel("URL", { exact: true }).fill(`${upstreamOrigin}/silo`)
  )
  await step("reload: Silo profiles for changed URL", () =>
    problemEditor.getByRole("button", { name: "Load profiles", exact: true }).click()
  )
  await step("select: recovered Silo profile", () =>
    problemEditor.getByRole("combobox", { name: "Silo profile", exact: true }).selectOption("admin-profile")
  )
  assert.equal(
    (
      await responseAfter(
        () => problemEditor.getByRole("button", { name: "Next: select libraries", exact: true }).click(),
        "/api/connections/libraries"
      )
    ).status(),
    200
  )
  await step("wait for: profile-independent libraries", () =>
    page.getByRole("dialog", { name: "Select libraries", exact: true }).waitFor()
  )
  assert.equal(requests.filter(request => request.path === "/silo/api/v2/libraries").at(-1).profileId, undefined)
  await capture("silo-profile-libraries-phone", "Silo libraries are listed independently of the selected profile")
  await closeDialog()
  passed("Silo Add connection picks a discovered profile and shows library problem details in UI and activity")

  const catalogBeforeAdd = outboundCount(request => request.path === "/silo/api/v2/catalog")
  const inventoryBeforeAdd = outboundCount(request => request.path === "/radarr/api/v3/movie")
  let editor = await addBase("silo", "Added Silo", "/silo")
  profileMode = "empty"
  await step("reload: empty Silo profiles", () =>
    editor.getByRole("button", { name: "Load profiles", exact: true }).click()
  )
  await step("wait: no profiles notice", () =>
    editor.getByText("This server returned no profiles.", { exact: true }).waitFor()
  )
  assert.equal(await editor.getByRole("button", { name: "Next: select libraries", exact: true }).isDisabled(), true)
  await capture("silo-profiles-empty-phone", "An empty profile list gives clear feedback and blocks library selection")
  profileMode = "denied"
  assert.equal(
    (
      await responseAfter(
        () => editor.getByRole("button", { name: "Load profiles", exact: true }).click(),
        "/api/connections/profiles"
      )
    ).status(),
    502
  )
  await until(
    () =>
      editor
        .getByRole("alert")
        .textContent()
        .then(text => text === "GET /api/v2/profiles: 403 Profile access denied"),
    "Profile discovery reports its upstream error"
  )
  await captureDialogTop(
    "silo-profiles-error-phone",
    "Profile discovery errors name the endpoint and status while the API key stays masked"
  )
  profileMode = "ok"
  await step("retry: Silo profiles", () => editor.getByRole("button", { name: "Load profiles", exact: true }).click())
  await step("select: recovered profile", () =>
    editor.getByRole("combobox", { name: "Silo profile", exact: true }).selectOption("admin-profile")
  )
  await capture(
    "silo-profile-picker-phone",
    "Silo profile picker lists named profiles from the server after URL and key entry"
  )
  await page.setViewportSize({ width: 1440, height: 900 })
  await captureDialogTop(
    "silo-profile-picker-desktop",
    "Named Silo profile choices replace the typed ID field on desktop"
  )
  await page.setViewportSize({ width: 390, height: 844 })
  let releaseLibraries
  libraryGate = new Promise(resolve => {
    releaseLibraries = resolve
  })
  const listing = page.waitForResponse(response => new URL(response.url()).pathname === "/api/connections/libraries", {
    timeout: WAIT_MS,
  })
  listing.catch(() => {})
  await step("click: Next: select libraries", () =>
    editor.getByRole("button", { name: "Next: select libraries", exact: true }).click({ timeout: WAIT_MS })
  )
  assert.equal(
    await bounded("read browser state", () =>
      editor.getByRole("button", { name: "Working...", exact: true }).isDisabled()
    ),
    true
  )
  await capture(
    "15-library-request-pending-phone",
    "The library step waits for the real media server without permitting a second submission"
  )
  await captureDialogTop(
    "15-library-request-pending-top-phone",
    "The pending connection dialog heading remains reachable by scrolling"
  )
  releaseLibraries()
  assert.equal((await listing).status(), 200)
  libraryGate = undefined
  editor = page.getByRole("dialog", { name: "Select libraries", exact: true })
  await step("wait for: Movies", () => editor.getByRole("checkbox", { name: /Movies/ }).waitFor({ timeout: WAIT_MS }))
  assert.equal(
    await bounded("read browser state", () => editor.getByRole("checkbox", { name: /Movies/ }).isChecked()),
    false
  )
  await capture("16-library-selection-none-phone", "Real libraries with no selected libraries, which is valid")
  const addedSilo = await saveNew("Added Silo", editor)
  assert.deepEqual(addedSilo.selectedLibraries, [])
  assert.equal(await observer.getByRole("option", { name: "Added Silo", exact: true }).count(), 0)
  assert.equal(scans().length, scansBeforeAdd)
  assert.equal(
    outboundCount(request => request.path === "/silo/api/v2/catalog"),
    catalogBeforeAdd,
    "No selected libraries means no media catalog reads"
  )

  await step("click: Edit Added Silo", () =>
    page.getByRole("button", { name: "Edit Added Silo", exact: true }).click({ timeout: WAIT_MS })
  )
  editor = page.getByRole("dialog")
  assert.equal(
    await bounded("read browser state", () => editor.getByLabel("Silo API key", { exact: true }).inputValue()),
    ""
  )
  await step("load: saved Silo profiles", () =>
    editor.getByRole("button", { name: "Load profiles", exact: true }).click()
  )
  await step("wait: saved profile retained", () =>
    editor
      .getByRole("combobox", { name: "Silo profile", exact: true })
      .getByRole("option", { name: "Owner", exact: true })
      .waitFor({ state: "attached" })
  )
  assert.equal(await editor.getByRole("combobox", { name: "Silo profile", exact: true }).inputValue(), "admin-profile")
  await step("select: another Silo profile", () =>
    editor.getByRole("combobox", { name: "Silo profile", exact: true }).selectOption("second-profile")
  )
  await capture(
    "silo-profile-edit-phone",
    "Saved Silo API key stays masked while the owner switches to another named profile"
  )
  await step("click: Next: select libraries", () =>
    editor.getByRole("button", { name: "Next: select libraries", exact: true }).click({ timeout: WAIT_MS })
  )
  await step("wait for: Select libraries", () =>
    page.getByRole("dialog", { name: "Select libraries", exact: true }).waitFor({ timeout: WAIT_MS })
  )
  await step("check: Movies", () => page.getByRole("checkbox", { name: /Movies/ }).check({ timeout: WAIT_MS }))
  const updated = await responseAfter(
    () =>
      page
        .getByRole("dialog")
        .getByRole("button", { name: "Save connection", exact: true })
        .click({ timeout: WAIT_MS }),
    `/api/connections/${addedSilo.id}`,
    "PUT"
  )
  assert.equal(updated.status(), 200)
  await step("wait for: Server", () =>
    observer
      .getByLabel("Server", { exact: true })
      .getByRole("option", { name: "Added Silo", exact: true })
      .waitFor({ timeout: WAIT_MS, state: "attached" })
  )
  passed("SSE updates another open Activity view after a saved connection without a page reload")
  await closePage(observer, "observer")
  await until(
    () => outboundCount(request => request.path === "/radarr/api/v3/movie") > inventoryBeforeAdd,
    "Selecting a library must read arr inventory for its first compare"
  )

  assert.equal(Object.hasOwn(updated.request().postDataJSON(), "credential"), false)
  assert.equal(
    (await savedConnections()).find(connection => connection.id === addedSilo.id).profileId,
    "second-profile"
  )
  assert.equal(
    (
      await responseAfter(
        () => page.getByRole("button", { name: "Test Added Silo", exact: true }).click(),
        `/api/connections/${addedSilo.id}/test`
      )
    ).status(),
    200
  )
  assert.ok(
    requests.some(request => request.path === "/silo/api/v2/system/info" && request.profileId === "second-profile"),
    "Connection test sends the selected saved profile"
  )
  await step("wait for: dialog hidden", () => page.getByRole("dialog").waitFor({ timeout: WAIT_MS, state: "hidden" }))
  await step("click: Edit Added Silo", () =>
    page.getByRole("button", { name: "Edit Added Silo", exact: true }).click({ timeout: WAIT_MS })
  )
  editor = page.getByRole("dialog")
  await step("fill: URL", () =>
    editor.getByLabel("URL", { exact: true }).fill(`${upstreamOrigin}/silo-other`, { timeout: WAIT_MS })
  )
  await step("reload: profiles at changed Silo URL", () =>
    editor.getByRole("button", { name: "Load profiles", exact: true }).click()
  )
  await step("select: profile at changed Silo URL", () =>
    editor.getByRole("combobox", { name: "Silo profile", exact: true }).selectOption("second-profile")
  )
  await step("click: Next: select libraries", () =>
    editor.getByRole("button", { name: "Next: select libraries", exact: true }).click({ timeout: WAIT_MS })
  )
  await step("wait for: Other Movies", () =>
    page
      .getByRole("dialog", { name: "Select libraries", exact: true })
      .getByRole("checkbox", { name: /Other Movies/ })
      .waitFor({ timeout: WAIT_MS })
  )
  assert.equal(await bounded("read browser state", () => page.getByRole("checkbox").count()), 1)
  await step("check: Other Movies", () =>
    page.getByRole("checkbox", { name: /Other Movies/ }).check({ timeout: WAIT_MS })
  )
  const changed = await responseAfter(
    () =>
      page
        .getByRole("dialog")
        .getByRole("button", { name: "Save connection", exact: true })
        .click({ timeout: WAIT_MS }),
    `/api/connections/${addedSilo.id}`,
    "PUT"
  )
  assert.equal(changed.status(), 200)
  assert.deepEqual((await savedConnections()).find(connection => connection.id === addedSilo.id)?.selectedLibraries, [
    "other",
  ])
  assert.equal(Object.hasOwn(changed.request().postDataJSON(), "credential"), false)
  await step("wait for: dialog hidden", () => page.getByRole("dialog").waitFor({ timeout: WAIT_MS, state: "hidden" }))
  await step("click: Edit Added Silo", () =>
    page.getByRole("button", { name: "Edit Added Silo", exact: true }).click({ timeout: WAIT_MS })
  )
  editor = page.getByRole("dialog")
  assert.equal(
    await bounded("read browser state", () => editor.getByLabel("URL", { exact: true }).inputValue()),
    `${upstreamOrigin}/silo-other`
  )
  assert.equal(
    await bounded("read browser state", () => editor.getByLabel("Silo API key", { exact: true }).inputValue()),
    ""
  )
  await step("click: Next: select libraries", () =>
    editor.getByRole("button", { name: "Next: select libraries", exact: true }).click({ timeout: WAIT_MS })
  )
  await step("wait for: Select libraries", () =>
    page.getByRole("dialog", { name: "Select libraries", exact: true }).waitFor({ timeout: WAIT_MS })
  )
  assert.equal(
    await bounded("read browser state", () => page.getByRole("checkbox", { name: /Other Movies/ }).isChecked()),
    true
  )
  await closeDialog()
  assert.ok(
    requests.some(
      request =>
        request.path === "/silo-other/api/v2/libraries" &&
        request.authorization === "Bearer fixture-created-silo-secret" &&
        request.profileId === undefined
    ),
    "Live listing uses the retained saved credential without a Silo profile"
  )
  passed("media-server create permits none; live edit lists different server library IDs and retains blank credentials")

  const beforePlexPins = outboundCount(request => request.path === "plex.tv/api/v2/pins")
  const beforePlexChecks = outboundCount(request => request.path === "plex.tv/api/v2/pins/42")
  editor = await addBase("plex", "Added Plex", "/plex-live")
  await step("click: Connect with Plex", () =>
    editor.getByRole("button", { name: "Connect with Plex", exact: true }).click({ timeout: WAIT_MS })
  )
  await step("wait for: Authorize on Plex", () =>
    editor.getByRole("link", { name: "Authorize on Plex", exact: true }).waitFor({ timeout: WAIT_MS })
  )
  await step("click: Next: select libraries", () =>
    editor.getByRole("button", { name: "Next: select libraries", exact: true }).click({ timeout: WAIT_MS })
  )
  await step("wait for: Waiting for Plex authorization", () =>
    editor.getByText(/Waiting for Plex authorization/).waitFor({ timeout: WAIT_MS })
  )
  await capture("17-plex-pending-phone", "Unclaimed Plex authorization leaves the connection unsaved")
  await captureDialogTop(
    "17-plex-pending-top-phone",
    "The pending Plex authorization notice and dialog heading are readable at the top"
  )
  assert.equal(
    (await savedConnections()).some(connection => connection.name === "Added Plex"),
    false
  )
  phase("Plex popup: wait for main-page popup event")
  const popupPromise = page.waitForEvent("popup", { timeout: WAIT_MS })
  popupPromise.catch(() => {})
  await step("click: Authorize on Plex", () =>
    editor.getByRole("link", { name: "Authorize on Plex", exact: true }).click({ timeout: WAIT_MS })
  )
  phase("Plex popup: await created page")
  const popup = await bounded("Plex popup creation", () => popupPromise)
  ownedPages.set(popup, "Plex popup")
  popup.setDefaultTimeout(WAIT_MS)
  popup.setDefaultNavigationTimeout(WAIT_MS)
  popup.on("close", () => ownedPages.delete(popup))
  phase("Plex popup: approve in isolated fixture")
  await step("click: Authorize curatebrr", () =>
    popup.getByRole("button", { name: "Authorize curatebrr", exact: true }).click({ timeout: WAIT_MS })
  )
  await step("wait for: Plex authorization complete", () =>
    popup.getByRole("heading", { name: "Plex authorization complete", exact: true }).waitFor({ timeout: WAIT_MS })
  )
  await closePage(popup, "Plex popup")
  await step("click: Next: select libraries", () =>
    editor.getByRole("button", { name: "Next: select libraries", exact: true }).click({ timeout: WAIT_MS })
  )
  await step("wait for: Music", () =>
    page
      .getByRole("dialog", { name: "Select libraries", exact: true })
      .getByRole("checkbox", { name: /Music/ })
      .waitFor({ timeout: WAIT_MS })
  )
  // Expire the upstream PIN now. Saving can succeed only with the exchanged
  // token retained by the backend, not with another exchange or browser token.
  plexExpired = true
  await step("check: Music", () => page.getByRole("checkbox", { name: /Music/ }).check({ timeout: WAIT_MS }))
  await capture("18-plex-authorized-libraries-phone", "Plex lists its actual libraries after owner approval")
  const addedPlex = await saveNew("Added Plex", page.getByRole("dialog"))
  assert.deepEqual(addedPlex.selectedLibraries, ["music"])
  assert.equal(
    outboundCount(request => request.path === "plex.tv/api/v2/pins"),
    beforePlexPins + 1
  )
  assert.equal(
    outboundCount(request => request.path === "plex.tv/api/v2/pins/42"),
    beforePlexChecks + 2
  )
  assert.ok(requests.filter(request => request.path.startsWith("plex.tv")).every(request => request.clientIdSet))
  const testedPlex = await responseAfter(
    () => page.getByRole("button", { name: "Test Added Plex", exact: true }).click({ timeout: WAIT_MS }),
    `/api/connections/${addedPlex.id}/test`
  )
  assert.equal(testedPlex.status(), 200)
  assert.ok(
    requests.some(
      request => request.path === "/plex-live/library/sections" && request.plexToken === "fixture-owner-token"
    )
  )
  assert.equal((await content()).includes("fixture-owner-token"), false)
  passed(
    "one Plex PIN flow stays pending until approval, lists libraries, saves with cached exchange after PIN expiry and tests successfully"
  )

  phase("connections: exercise all arr and notification CRUD actions")
  for (const kind of ["radarr", "sonarr", "lidarr", "discord"]) {
    phase(`connections: CRUD kind ${kind}`)
    const name = `Added ${kind}`
    const before = scans().length
    const libraryPath = `/${kind}-new/api/v3/${kind === "sonarr" ? "series" : "movie"}`
    const libraryBefore = outboundCount(request => request.path === libraryPath)
    editor = await addBase(kind, name, `/${kind}-new`)
    const created = await saveNew(name, editor)
    if (kind !== "discord") {
      const row = page
        .locator(".connectionrow")
        .filter({ has: page.getByRole("button", { name: `Edit ${name}`, exact: true }) })
      const webhookURL = `${origin}/webhooks/arr/${created.id}`
      await step("webhook: full URL visible", () => row.getByText(webhookURL, { exact: true }).waitFor())
      await step("webhook: credentials badge set", () =>
        row.getByText("Webhook credentials set", { exact: true }).waitFor()
      )
      await step("webhook: grant clipboard permissions", () =>
        context.grantPermissions(["clipboard-read", "clipboard-write"], { origin })
      )
      await step("webhook: copy URL", () =>
        row.getByRole("button", { name: `Copy ${name} webhook URL`, exact: true }).click()
      )
      assert.equal(await page.evaluate(() => navigator.clipboard.readText()), webhookURL)
      await capture(
        `${kind}-webhook-setup-phone`,
        "Arr connection shows its full webhook URL, copy button and stored credential badge",
        row
      )
      if (kind === "lidarr") {
        await page.setViewportSize({ width: 1440, height: 900 })
        await capture("arr-webhook-setup-desktop", "All arr connection cards expose their own webhook setup on desktop")
        await page.setViewportSize({ width: 390, height: 844 })
      }
    }
    const tested = await responseAfter(
      () => page.getByRole("button", { name: `Test ${name}`, exact: true }).click({ timeout: WAIT_MS }),
      `/api/connections/${created.id}/test`
    )
    assert.equal(tested.status(), 200)
    if (["radarr", "sonarr"].includes(kind)) {
      await until(
        () => outboundCount(request => request.path === libraryPath) > libraryBefore,
        "Adding an arr imports its current library"
      )
      if (kind === "sonarr") {
        await until(
          () =>
            movies("sonarr").every(series =>
              requests.some(
                request =>
                  request.path === "/sonarr-new/api/v3/episodefile" &&
                  new URLSearchParams(request.query).get("seriesId") === String(series.id)
              )
            ),
          "Sonarr imports each series' current episode files"
        )
      }
      assert.equal(
        outboundCount(request => request.path.startsWith(`/${kind}-new/api/v3/history`)),
        0,
        "Initial library import reads no history"
      )
      const row = page
        .locator(".connectionrow")
        .filter({ has: page.getByRole("button", { name: `Edit ${name}`, exact: true }) })
      await step(`${kind}: wait for successful initial poll`, () =>
        row.getByText("Poll healthy", { exact: true }).waitFor()
      )
      const wake = async () => {
        const response = await step(`${kind}: deliver authenticated webhook`, () =>
          context.request.post(`${origin}/webhooks/arr/${created.id}`, {
            headers: {
              Authorization: `Basic ${Buffer.from("fixture-created-webhook-user:fixture-created-webhook-password").toString("base64")}`,
            },
            data: { eventType: "Download" },
            timeout: WAIT_MS,
          })
        )
        assert.equal(response.status(), 204)
      }
      failedArr = kind
      await wake()
      await step(`${kind}: wait for failed poll`, () => row.getByText("Poll failed", { exact: true }).waitFor())
      assert.equal(await row.getByText("arr unreachable (HTTP 503)", { exact: true }).count(), 1)
      assert.equal(
        (await savedConnections()).find(connection => connection.id === created.id).health.lastError,
        "arr unreachable (HTTP 503)"
      )
      assert.equal((await content()).includes("fixture-created-private-error"), false)
      await capture(
        `r1-${kind}-poll-failed-phone`,
        "Latest background poll failure shows a sanitized error in Connections"
      )
      await step("viewport: 1440x900", () => page.setViewportSize({ width: 1440, height: 900 }))
      await capture(`r1-${kind}-poll-failed-desktop`, "The connection row shows its failed poll at desktop width")
      await step("viewport: 390x844", () => page.setViewportSize({ width: 390, height: 844 }))
      failedArr = undefined
      await wake()
      await step(`${kind}: wait for recovered poll`, () => row.getByText("Poll healthy", { exact: true }).waitFor())
      assert.equal(await row.getByText("arr unreachable (HTTP 503)", { exact: true }).count(), 0)
      await capture(
        `r1-${kind}-poll-recovered-phone`,
        "The next successful background poll clears the error without reloading"
      )
      passed(`${kind} background poll status reaches Connections over SSE and clears after recovery`)
    } else if (kind === "lidarr") {
      assert.equal(
        outboundCount(request => request.path.includes("/lidarr-new/") && request.path.includes("history")),
        0
      )
    }
    assert.equal(scans().length, before, "Adding an arr or notification connection sends no refresh")
    await step(`click: Edit ${name}`, () =>
      page.getByRole("button", { name: `Edit ${name}`, exact: true }).click({ timeout: WAIT_MS })
    )
    editor = page.getByRole("dialog")
    const secretInput = editor.getByLabel(kind === "discord" ? "Discord webhook URL" : "API key", { exact: true })
    assert.equal(await bounded("read browser state", () => secretInput.inputValue()), "")
    if (kind !== "discord") {
      assert.equal(
        await bounded("read browser state", () => editor.getByLabel("Webhook username", { exact: true }).inputValue()),
        ""
      )
      assert.equal(
        await bounded("read browser state", () => editor.getByLabel("Webhook password", { exact: true }).inputValue()),
        ""
      )
    }
    await step("fill: Name", () =>
      editor.getByLabel("Name", { exact: true }).fill(`${name} edited`, { timeout: WAIT_MS })
    )
    const edit = await responseAfter(
      () => editor.getByRole("button", { name: "Save connection", exact: true }).click({ timeout: WAIT_MS }),
      `/api/connections/${created.id}`,
      "PUT"
    )
    assert.equal(edit.status(), 200)
    const input = edit.request().postDataJSON()
    for (const field of ["credential", "webhookUsername", "webhookPassword"])
      assert.equal(Object.hasOwn(input, field), false)
    await step("wait for: dialog hidden", () => page.getByRole("dialog").waitFor({ timeout: WAIT_MS, state: "hidden" }))
    await step(`click: Edit ${name} edited`, () =>
      page.getByRole("button", { name: `Edit ${name} edited`, exact: true }).click({ timeout: WAIT_MS })
    )
    assert.equal(
      await bounded("read browser state", () =>
        page.getByRole("dialog").getByLabel("Name", { exact: true }).inputValue()
      ),
      `${name} edited`
    )
    await closeDialog()
    const retest = await responseAfter(
      () => page.getByRole("button", { name: `Test ${name} edited`, exact: true }).click({ timeout: WAIT_MS }),
      `/api/connections/${created.id}/test`
    )
    assert.equal(retest.status(), 200)
    if (kind !== "discord")
      assert.ok(
        requests.some(
          request => request.path.startsWith(`/${kind}-new/`) && request.apiKey === `fixture-created-${kind}-secret`
        ),
        "Retesting uses the retained arr API key"
      )
    if (kind !== "discord") {
      const webhookURL = `${origin}/webhooks/arr/${created.id}`
      async function webhookStatus(user, password) {
        const response = await fetchWithTimeout(webhookURL, {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
            Authorization: `Basic ${Buffer.from(`${user}:${password}`).toString("base64")}`,
          },
          body: JSON.stringify({ eventType: "Test" }),
        })
        return response.status
      }
      assert.equal(
        await webhookStatus("fixture-created-webhook-user", "fixture-created-webhook-password"),
        204,
        "Omitted fields retain valid webhook credentials"
      )
      await step(`click: Edit ${name} edited`, () =>
        page.getByRole("button", { name: `Edit ${name} edited`, exact: true }).click({ timeout: WAIT_MS })
      )
      editor = page.getByRole("dialog")
      await step("check: Clear webhook credentials", () =>
        editor.getByRole("checkbox", { name: "Clear webhook credentials", exact: true }).check({ timeout: WAIT_MS })
      )
      assert.equal(await editor.getByLabel("Webhook username", { exact: true }).isDisabled(), true)
      assert.equal(await editor.getByLabel("Webhook password", { exact: true }).isDisabled(), true)
      if (kind === "radarr") {
        await capture(
          "53-clear-webhook-phone",
          "Explicit clear choice disables credential inputs and explains that saving refuses webhooks"
        )
        await step("scroll: webhook clear save", () =>
          editor
            .getByRole("button", { name: "Save connection", exact: true })
            .scrollIntoViewIfNeeded({ timeout: WAIT_MS })
        )
        await capture(
          "53-clear-webhook-phone-bottom",
          "The full webhook refusal warning and Save connection are readable at the bottom of the phone dialog"
        )
        await page.setViewportSize({ width: 1440, height: 900 })
        await captureDialogTop(
          "53-clear-webhook-desktop",
          "Clear webhook credentials remains readable in the desktop connection form"
        )
        await page.setViewportSize({ width: 390, height: 844 })
      }
      const cleared = await responseAfter(
        () => editor.getByRole("button", { name: "Save connection", exact: true }).click({ timeout: WAIT_MS }),
        `/api/connections/${created.id}`,
        "PUT"
      )
      assert.equal(cleared.status(), 200)
      await step("wait for: cleared dialog hidden", () =>
        page.getByRole("dialog").waitFor({ state: "hidden", timeout: WAIT_MS })
      )
      assert.equal(
        await webhookStatus("fixture-created-webhook-user", "fixture-created-webhook-password"),
        401,
        "Clearing refuses the previously working credentials"
      )
      await step("webhook: badge reflects cleared credentials", () =>
        page
          .locator(".connectionrow")
          .filter({ has: page.getByRole("button", { name: `Edit ${name} edited`, exact: true }) })
          .getByText("Webhook credentials not set", { exact: true })
          .waitFor()
      )
      await capture(
        `${kind}-webhook-credentials-unset-phone`,
        "Clearing stored credentials changes the arr badge to Webhook credentials not set while its URL remains available",
        page
          .locator(".connectionrow")
          .filter({ has: page.getByRole("button", { name: `Edit ${name} edited`, exact: true }) })
      )
      await step(`reopen: ${name} edited`, () =>
        page.getByRole("button", { name: `Edit ${name} edited`, exact: true }).click({ timeout: WAIT_MS })
      )
      editor = page.getByRole("dialog")
      assert.equal(
        await editor.getByRole("checkbox", { name: "Clear webhook credentials", exact: true }).isChecked(),
        false
      )
      await step("fill: replacement webhook username", () =>
        editor
          .getByLabel("Webhook username", { exact: true })
          .fill("fixture-replacement-webhook-user", { timeout: WAIT_MS })
      )
      await step("fill: replacement webhook password", () =>
        editor
          .getByLabel("Webhook password", { exact: true })
          .fill("fixture-replacement-webhook-password", { timeout: WAIT_MS })
      )
      const restored = await responseAfter(
        () => editor.getByRole("button", { name: "Save connection", exact: true }).click({ timeout: WAIT_MS }),
        `/api/connections/${created.id}`,
        "PUT"
      )
      assert.equal(restored.status(), 200)
      await step("wait for: restored dialog hidden", () =>
        page.getByRole("dialog").waitFor({ state: "hidden", timeout: WAIT_MS })
      )
      assert.equal(await webhookStatus("fixture-created-webhook-user", "fixture-created-webhook-password"), 401)
      assert.equal(
        await webhookStatus("fixture-replacement-webhook-user", "fixture-replacement-webhook-password"),
        204,
        "New credentials restore webhooks"
      )
      passed(`${kind} form clears webhook credentials, refuses old credentials and accepts newly saved ones`)
    }
  }
  passed(
    "Radarr, Sonarr, Lidarr and Discord add, test, edit, reopen and retain omitted secrets; initial library import reads no history and sends no refresh"
  )

  await step("click: Edit Added Plex", () =>
    page.getByRole("button", { name: "Edit Added Plex", exact: true }).click({ timeout: WAIT_MS })
  )
  editor = page.getByRole("dialog")
  await step("fill: Name", () =>
    editor.getByLabel("Name", { exact: true }).fill("Added Plex edited", { timeout: WAIT_MS })
  )
  await step("click: Next: select libraries", () =>
    editor.getByRole("button", { name: "Next: select libraries", exact: true }).click({ timeout: WAIT_MS })
  )
  await step("wait for: Select libraries", () =>
    page.getByRole("dialog", { name: "Select libraries", exact: true }).waitFor({ timeout: WAIT_MS })
  )
  assert.equal(
    await bounded("read browser state", () => page.getByRole("checkbox", { name: /Music/ }).isChecked()),
    true
  )
  const editedPlex = await responseAfter(
    () =>
      page
        .getByRole("dialog")
        .getByRole("button", { name: "Save connection", exact: true })
        .click({ timeout: WAIT_MS }),
    `/api/connections/${addedPlex.id}`,
    "PUT"
  )
  assert.equal(editedPlex.status(), 200)
  assert.equal(Object.hasOwn(editedPlex.request().postDataJSON(), "credential"), false)
  assert.equal(Object.hasOwn(editedPlex.request().postDataJSON(), "plexPin"), false)
  await step("wait for: dialog hidden", () => page.getByRole("dialog").waitFor({ timeout: WAIT_MS, state: "hidden" }))
  await step("wait for: Edit Added Plex edited", () =>
    page.getByRole("button", { name: "Edit Added Plex edited", exact: true }).waitFor({ timeout: WAIT_MS })
  )
  passed("Plex edit reuses its encrypted saved token while the original PIN is expired")

  await stop()
  await start(transport.proxyURL, transport.certificate, false)
  await step("webhook: open app with publicURL unset", () =>
    page.goto(`${origin}/connections`, { waitUntil: "domcontentloaded" })
  )
  await step("webhook: unset publicURL guidance", () =>
    page
      .getByText("Set publicURL in config.toml to show this connection's webhook URL.", { exact: true })
      .first()
      .waitFor()
  )
  assert.equal(await page.getByRole("button", { name: /Copy .* webhook URL/ }).count(), 0)
  await capture(
    "arr-webhook-public-url-unset-phone",
    "Every arr shows config.toml guidance when publicURL is unset, without a broken URL or copy action"
  )
  await page.setViewportSize({ width: 1440, height: 900 })
  await capture("arr-webhook-public-url-unset-desktop", "Unset publicURL guidance remains readable on desktop")
  await page.setViewportSize({ width: 390, height: 844 })
  passed("unset publicURL gives actionable webhook guidance for every arr")
  await navigate("Account")
  await step("clipboard: grant permissions to isolated origin", () =>
    context.grantPermissions(["clipboard-read", "clipboard-write"], { origin })
  )
  secretResultPending = true
  const generated = await responseAfter(
    () => page.getByRole("button", { name: "Generate API key", exact: true }).click({ timeout: WAIT_MS }),
    "/api/auth/api-key"
  )
  assert.equal(generated.status(), 200)
  await step("wait for: Copy API key", () =>
    page.getByRole("dialog").getByRole("button", { name: "Copy API key", exact: true }).waitFor({ timeout: WAIT_MS })
  )
  await step("click: Copy API key", () =>
    page.getByRole("dialog").getByRole("button", { name: "Copy API key", exact: true }).click({ timeout: WAIT_MS })
  )
  await step("wait for: Copied", () =>
    page.getByRole("dialog").getByText("Copied", { exact: true }).waitFor({ timeout: WAIT_MS })
  )
  const firstKey = await step("clipboard: read generated integration key", () =>
    page.evaluate(() => navigator.clipboard.readText())
  )
  secretValues.push(firstKey)
  assert.ok(typeof firstKey === "string" && firstKey.length > 20, "Clipboard supplies an integration key")
  assert.equal((await content()).includes(firstKey), false)
  assert.equal((await fetchWithTimeout(`${origin}/api/auth/me`, { headers: { "X-API-Key": firstKey } })).status, 200)
  secretResultPending = false
  await capture(
    "19-api-key-result-phone",
    "The generated integration key remains absent from the DOM after the user copies it"
  )
  await step("click: Close panel", () =>
    page.getByRole("dialog").getByRole("button", { name: "Close panel", exact: true }).click({ timeout: WAIT_MS })
  )
  await step("wait for: dialog hidden", () => page.getByRole("dialog").waitFor({ timeout: WAIT_MS, state: "hidden" }))
  await step("click: Rotate API key", () =>
    page.getByRole("button", { name: "Rotate API key", exact: true }).click({ timeout: WAIT_MS })
  )
  secretResultPending = true
  await responseAfter(
    () =>
      page.getByRole("dialog").getByRole("button", { name: "Rotate API key", exact: true }).click({ timeout: WAIT_MS }),
    "/api/auth/api-key"
  )
  await step("wait for: Copy API key", () =>
    page.getByRole("dialog").getByRole("button", { name: "Copy API key", exact: true }).waitFor({ timeout: WAIT_MS })
  )
  await step("click: Copy rotated API key", () =>
    page.getByRole("dialog").getByRole("button", { name: "Copy API key", exact: true }).click({ timeout: WAIT_MS })
  )
  await step("wait for: Copied rotated key", () =>
    page.getByRole("dialog").getByText("Copied", { exact: true }).waitFor({ timeout: WAIT_MS })
  )
  const nextKey = await step("clipboard: read rotated integration key", () =>
    page.evaluate(() => navigator.clipboard.readText())
  )
  secretValues.push(nextKey)
  assert.ok(nextKey !== firstKey, "Rotation replaces the previous key")
  assert.equal((await content()).includes(nextKey), false)
  assert.equal((await fetchWithTimeout(`${origin}/api/auth/me`, { headers: { "X-API-Key": nextKey } })).status, 200)
  secretResultPending = false
  await step("clipboard: simulate rejected write", () =>
    page.evaluate(() => {
      Object.defineProperty(navigator.clipboard, "writeText", {
        configurable: true,
        value: () => Promise.reject(new Error("Fixture clipboard unavailable")),
      })
    })
  )
  await step("click: Copy API key", () =>
    page.getByRole("dialog").getByRole("button", { name: "Copy API key", exact: true }).click({ timeout: WAIT_MS })
  )
  phase("clipboard: wait for download fallback")
  const downloadPromise = page.waitForEvent("download", { timeout: WAIT_MS })
  downloadPromise.catch(() => {})
  await step("click: Download key", () =>
    page
      .getByRole("dialog")
      .getByRole("button", { name: /Download key/ })
      .click({ timeout: WAIT_MS })
  )
  const download = await downloadPromise
  const downloaded = path.join(directory, "downloaded-key.txt")
  await step("clipboard: save isolated download", () => download.saveAs(downloaded))
  assert.ok((await readFile(downloaded, "utf8")).trim() === nextKey, "Downloaded file contains the rotated key")
  assert.equal((await content()).includes(nextKey), false)
  await capture(
    "20-api-key-clipboard-fallback-phone",
    "Clipboard failure offers a key download without rendering the secret"
  )
  await step("click: Close panel", () =>
    page.getByRole("dialog").getByRole("button", { name: "Close panel", exact: true }).click({ timeout: WAIT_MS })
  )
  // Use a separate request without the signed-in browser session to prove rotation.
  assert.equal((await fetchWithTimeout(`${origin}/api/auth/me`, { headers: { "X-API-Key": firstKey } })).status, 401)
  passed("API key generate, copy, confirmed rotation and clipboard download fallback keep secrets out of the DOM")

  await navigate("Connections")
  phase("connections: confirm removal of every isolated fixture")
  for (const connection of await savedConnections()) {
    phase(`connections: remove ${connection.kind} named ${connection.name}`)
    await step(`click: Remove ${connection.name}`, () =>
      page.getByRole("button", { name: `Remove ${connection.name}`, exact: true }).click({ timeout: WAIT_MS })
    )
    const dialog = page.getByRole("dialog")
    assert.ok(
      (await savedConnections()).some(item => item.id === connection.id),
      "Opening confirmation does not remove a connection"
    )
    const removed = await responseAfter(
      () => dialog.getByRole("button", { name: "Remove connection", exact: true }).click({ timeout: WAIT_MS }),
      `/api/connections/${connection.id}`,
      "DELETE"
    )
    assert.equal(removed.status(), 204)
    await step("wait for: dialog hidden", () => page.getByRole("dialog").waitFor({ timeout: WAIT_MS, state: "hidden" }))
    assert.equal(
      (await savedConnections()).some(item => item.id === connection.id),
      false
    )
    await step("wait for: removed connection leaves the list", () =>
      page.getByRole("button", { name: `Edit ${connection.name}`, exact: true }).waitFor({
        timeout: WAIT_MS,
        state: "detached",
      })
    )
  }
  await capture("21-connections-empty-phone", "Both connection groups show their empty states after confirmed removals")
  await page.locator(".nav a[href='/activity']").waitFor({ state: "detached", timeout: WAIT_MS })
  for (const path of ["activity", "mismatches", "servers"]) {
    assert.equal(await page.locator(`.nav a[href='/${path}']`).count(), 0)
    await page.goto(`${origin}/${path}`, { waitUntil: "domcontentloaded" })
    await page.getByRole("heading", { name: "Needs setup" }).waitFor({ timeout: WAIT_MS })
    await capture(`22-${path}-empty-phone`, "A bookmark without its connections names the missing setup")
  }
  passed("Removing the last connection hides unusable screens and keeps Account accessible")
  await navigate("Account")
  const signedOut = await responseAfter(
    () => page.locator(".account").getByRole("button", { name: "Sign out", exact: true }).click({ timeout: WAIT_MS }),
    "/api/auth/sign-out"
  )
  assert.equal(signedOut.status(), 204)
  await step("wait for: Sign in", () =>
    page.getByRole("heading", { name: "Sign in", exact: true }).waitFor({ timeout: WAIT_MS })
  )
  assert.equal((await api("get", `${origin}/api/auth/me`)).status(), 401)
  assert.equal((await content()).includes(firstKey), false)
  assert.equal((await content()).includes(nextKey), false)
  passed("sign-out clears the local session and discards generated-key dialog state")
  assert.deepEqual(browserErrors, [], "No browser runtime errors")
  assert.ok(
    secretValues.every(secret => !appLog.includes(secret)),
    "Application logs contain no owner password or generated API key"
  )
  assert.deepEqual(failures, [], "Every upstream request used a declared fixture route")
  assert.equal(
    scans().some(request =>
      ["/server/library", "/server/library/Movies", "/server/library/TV Shows", "/server/library/Music"].includes(
        JSON.parse(request.body).path
      )
    ),
    false,
    "No full-library scan or root refresh"
  )
  phase("all acceptance assertions completed")
}

function report(result, error) {
  return {
    revision: process.env.CURATEBRR_TEST_REVISION || process.env.GITHUB_SHA || "working-tree",
    origin,
    result,
    error: error ? redact(error.message || String(error)) : undefined,
    currentPhase,
    failedPhase,
    phases,
    checks,
    captures,
    secretResultPending,
    ownedPages: [...ownedPages.values()],
    upstreamRequests: requests.map(({ method, path: endpoint, query }) => ({ method, path: endpoint, query })),
    failures,
    requestSubmissions,
    requestWrites: requests
      .filter(
        request =>
          ["POST", "PUT"].includes(request.method) &&
          /^\/(radarr|sonarr)\/api\/v3\/(movie|series(?:\/31)?|seasonpass|episode\/monitor|command)$/.test(request.path)
      )
      .map(({ method, path: endpoint, query, body }) => ({ method, path: endpoint, query, body: JSON.parse(body) })),
  }
}
function killOwned() {
  for (const child of children) if (child?.exitCode === null) child.kill("SIGKILL")
  if (browserProcess?.exitCode === null) browserProcess.kill("SIGKILL")
  for (const socket of sockets) socket.destroy()
}
async function cleanup() {
  phase("cleanup: close owned browser, Go child and fixture sockets")
  const outcomes = await Promise.allSettled([
    bounded("close owned browser", () => browser?.close(), CLEANUP_MS).finally(() => {
      if (browserProcess?.exitCode === null) browserProcess.kill("SIGKILL")
    }),
    stop(),
    bounded(
      "close fixture sockets and listeners",
      async () => {
        for (const socket of sockets) socket.destroy()
        await Promise.all(
          [proxy, oauth, upstream].filter(Boolean).map(service => new Promise(resolve => service.close(resolve)))
        )
      },
      CLEANUP_MS
    ),
  ])
  const cleanupErrors = outcomes.filter(outcome => outcome.status === "rejected").map(outcome => outcome.reason)
  for (const error of cleanupErrors) console.error(`CLEANUP: ${redact(error.message || String(error))}`)
  killOwned()
  await Promise.all([
    bounded(
      "write redacted application log",
      () => writeFile(path.join(evidence, "app.log"), redact(appLog)),
      CLEANUP_MS
    ),
    bounded(
      "remove isolated fixture scratch directory",
      () => rm(directory, { recursive: true, force: true }),
      CLEANUP_MS
    ),
  ])
  if (cleanupErrors.length) throw new AggregateError(cleanupErrors, "Owned resource cleanup did not complete normally")
}
let exitCode = 0
let failure
let scriptTimer
try {
  await Promise.race([
    exercise(),
    new Promise((_, reject) => {
      scriptTimer = setTimeout(
        () => {
          failedPhase = currentPhase
          stopping = true
          deadlineExceeded = true
          const error = new Error(`Whole script exceeded ${SCRIPT_MS}ms during ${failedPhase}`)
          console.error(redact(error.message))
          writeFileSync(path.join(evidence, "report.json"), JSON.stringify(report("FAILED", error), null, 2))
          forceExitTimer = setTimeout(() => {
            killOwned()
            process.exit(1)
          }, 10_000)
          reject(error)
        },
        Math.max(1, SCRIPT_MS - (Date.now() - startedAt))
      )
    }),
  ])
  writeFileSync(path.join(evidence, "report.json"), JSON.stringify(report("PASSED"), null, 2))
} catch (error) {
  clearTimeout(scriptTimer)
  failure = error
  exitCode = 1
  failedPhase ??= currentPhase
  stopping = true
  console.error(`FAILED during ${failedPhase}: ${redact(error.stack || String(error))}`)
  // Write partial proof before asking a possibly stalled renderer for evidence.
  writeFileSync(path.join(evidence, "report.json"), JSON.stringify(report("FAILED", error), null, 2))
  if (page && !page.isClosed() && !deadlineExceeded && !secretResultPending) {
    try {
      await bounded("collect redacted failure evidence", async () => {
        phase("failure evidence: redact secret values")
        await bounded("redact failure DOM", () =>
          page.evaluate(values => {
            for (const input of document.querySelectorAll("input[type=password]")) {
              input.value = ""
              input.setAttribute("value", "")
            }
            const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT)
            for (let node = walker.nextNode(); node; node = walker.nextNode()) {
              for (const value of values) if (value) node.textContent = node.textContent.replaceAll(value, "[REDACTED]")
            }
            for (const element of document.querySelectorAll("*"))
              for (const attribute of element.attributes) {
                for (const value of values)
                  if (value && attribute.value.includes(value))
                    element.setAttribute(attribute.name, attribute.value.replaceAll(value, "[REDACTED]"))
              }
          }, secretValues)
        )
        phase("failure evidence: screenshot and DOM")
        await bounded("failure screenshot", () =>
          page.screenshot({ path: path.join(evidence, "failure.png"), fullPage: true, timeout: WAIT_MS })
        )
        const html = await content()
        writeFileSync(path.join(evidence, "failure-dom.html"), redact(html))
      })
    } catch (captureError) {
      console.error(`FAILURE EVIDENCE: ${redact(captureError.message || String(captureError))}`)
    }
  }
  writeFileSync(path.join(evidence, "report.json"), JSON.stringify(report("FAILED", error), null, 2))
} finally {
  stopping = true
  clearTimeout(scriptTimer)
  forceExitTimer ??= setTimeout(() => {
    killOwned()
    process.exit(1)
  }, 15_000)
  try {
    await cleanup()
  } catch (cleanupError) {
    exitCode = 1
    failure ??= cleanupError
    console.error(`CLEANUP FAILED: ${redact(cleanupError.message || String(cleanupError))}`)
  }
  phase(`finished: ${exitCode === 0 ? "PASSED" : "FAILED"}`)
  writeFileSync(
    path.join(evidence, "report.json"),
    JSON.stringify(report(exitCode === 0 ? "PASSED" : "FAILED", failure), null, 2)
  )
  clearTimeout(forceExitTimer)
  // A broken driver must not keep this completed test process alive.
  await bounded("flush test output", () => new Promise(resolve => process.stdout.write("", resolve)), 1_000).catch(
    () => {}
  )
  process.exit(exitCode)
}
