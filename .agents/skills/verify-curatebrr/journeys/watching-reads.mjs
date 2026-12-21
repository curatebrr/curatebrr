// SPDX-License-Identifier: GPL-2.0-or-later

import { mkdirSync, readFileSync, writeFileSync } from "node:fs"
import path from "node:path"

// Run `fixture watching` first. Holds two Watching tabs open for five minutes while
// the journey also reads /api/streams every second, then makes Silo answer slowly
// for 30 seconds, then closes every tab. Silo session reads must stay at one per
// five seconds while open and stop when closed, and a slow Silo must not hold the list.
const OPEN_MS = Number(process.env.WATCHING_OPEN_MS || 300_000)
const SLOW_MS = 30_000
const SILO_DELAY_MS = 3000
const CLOSED_MS = 30_000

export default async function ({ page, context, origin, navigate, api, upstream, assert, wait }) {
  const run = JSON.parse(readFileSync(path.resolve(".evidence/verify/instance.json"), "utf8"))
  const streams = path.join(run.scratch, "streams.json")
  writeFileSync(streams, JSON.stringify({ plex: [], silo: [] }))
  const reads = () => upstream.requests().filter(request => request.path === "/silo/api/v2/admin/sessions")
  await navigate("Playing")
  const second = await context.newPage()
  await second.goto(`${origin}/watching`)
  await second.getByRole("heading", { name: "Playing", exact: true }).waitFor()
  const openedAt = Date.now()
  let apiReads = 0
  while (Date.now() - openedAt < OPEN_MS) {
    assert.equal((await api("GET", "/api/streams")).status, 200)
    apiReads++
    await wait(1000)
  }
  const open = reads().filter(request => Date.parse(request.at) >= openedAt)
  const gaps = open.slice(1).map((request, i) => Date.parse(request.at) - Date.parse(open[i].at))
  // Silo now answers each session read three seconds late; the list must not wait for it.
  writeFileSync(streams, JSON.stringify({ plex: [], silo: [], siloDelayMs: SILO_DELAY_MS }))
  const slowFrom = Date.now()
  const slow = []
  while (Date.now() - slowFrom < SLOW_MS) {
    const began = Date.now()
    const response = await api("GET", "/api/streams")
    assert.equal(response.status, 200)
    const silo = response.json.servers.find(server => server.kind === "silo")
    const plex = response.json.servers.find(server => server.kind === "plex")
    slow.push({ ms: Date.now() - began, siloAnswered: silo.available, plexAvailable: plex.available, count: response.json.count })
    await wait(1000)
  }
  writeFileSync(streams, JSON.stringify({ plex: [], silo: [] }))
  const slowReads = reads().filter(request => Date.parse(request.at) >= slowFrom && Date.parse(request.at) < slowFrom + SLOW_MS)
  const slowGaps = slowReads.slice(1).map((request, i) => Date.parse(request.at) - Date.parse(slowReads[i].at))
  await second.close()
  await page.goto("about:blank")
  await wait(5000)
  const closedAt = Date.now()
  await wait(CLOSED_MS)
  const closed = reads().filter(request => Date.parse(request.at) >= closedAt)
  const report = {
    openSeconds: OPEN_MS / 1000,
    tabs: 2,
    apiReads,
    siloReadsOpen: open.length,
    allowedOpen: Math.floor(OPEN_MS / 5000) + 1,
    minimumGapMs: Math.min(...gaps),
    medianGapMs: gaps.toSorted((a, b) => a - b)[Math.floor(gaps.length / 2)],
    slowSiloSeconds: SLOW_MS / 1000,
    slowSiloDelayMs: SILO_DELAY_MS,
    slowListReads: slow.length,
    slowListMaxMs: Math.max(...slow.map(read => read.ms)),
    slowListSiloUnknown: slow.filter(read => !read.siloAnswered && read.count === null).length,
    slowListPlexAvailable: slow.filter(read => read.plexAvailable).length,
    slowSiloReads: slowReads.length,
    slowMinimumGapMs: Math.min(...slowGaps),
    closedSeconds: CLOSED_MS / 1000,
    siloReadsClosed: closed.length,
  }
  mkdirSync(".evidence/watching", { recursive: true })
  writeFileSync(".evidence/watching/silo-reads.json", JSON.stringify(report, null, 2))
  console.log(JSON.stringify(report))
  assert(report.siloReadsOpen > 0, "no Silo session reads while the page was open")
  assert(report.siloReadsOpen <= report.allowedOpen, "more than one Silo session read per five seconds")
  // The stub stamps requests to the millisecond; only that rounding is tolerated.
  assert(report.minimumGapMs >= 4999, "two Silo session reads closer than five seconds")
  assert(report.slowListMaxMs < 1500, "a slow Silo held the stream list")
  assert(report.slowListSiloUnknown > 0, "Silo never showed as Unknown while its read was in flight")
  assert.equal(report.slowListPlexAvailable, report.slowListReads, "Plex waited on Silo")
  assert(report.slowMinimumGapMs >= 4999, "two slow Silo session reads closer than five seconds")
  assert.equal(report.siloReadsClosed, 0, "Silo session reads continued with no page open")
}
