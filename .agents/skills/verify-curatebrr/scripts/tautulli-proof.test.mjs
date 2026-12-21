// SPDX-License-Identifier: GPL-2.0-or-later
import test from "node:test"
import assert from "node:assert/strict"
import { spawnSync } from "node:child_process"
import { mkdirSync, readFileSync, writeFileSync, rmSync } from "node:fs"
import path from "node:path"

test("failed attempts cannot leave a VERIFIED report", () => {
  const file = path.resolve(".evidence/tautulli/reset-test.json")
  mkdirSync(path.dirname(file), { recursive: true })
  writeFileSync(file, JSON.stringify({ verdict: "VERIFIED" }))
  try {
    const result = spawnSync(
      process.execPath,
      [".agents/skills/verify-curatebrr/scripts/tautulli-proof.mjs", "reset-test", "/no-such-curatebrr-binary"],
      { encoding: "utf8", timeout: 15000 }
    )
    assert.notEqual(result.status, 0)
    assert.equal(JSON.parse(readFileSync(file, "utf8")).verdict, "NOT VERIFIED")
  } finally {
    rmSync(file, { force: true })
  }
})

import http from "node:http"
import { request, until } from "./tautulli-request.mjs"
test("request deadline covers a stalled response body", async () => {
  const server = http.createServer((req, res) => {
    res.writeHead(200, { "Content-Type": "application/json" })
    res.write('{"status":')
  })
  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve))
  try {
    const outcome = await Promise.race([
      request(`http://127.0.0.1:${server.address().port}`, {}, 30).then(
        () => "unexpected success",
        error => error.name
      ),
      new Promise(resolve => setTimeout(() => resolve("no timeout"), 250)),
    ])
    assert.notEqual(outcome, "no timeout")
    assert.match(outcome, /TimeoutError|AbortError/)
  } finally {
    server.closeAllConnections()
    await new Promise(resolve => server.close(resolve))
  }
})

import { tautulliRow, tautulliPage } from "./tautulli-data.mjs"
test("source fixtures retain empty movie indexes and mixed identifier types", () => {
  const movie = tautulliRow(0),
    episode = tautulliRow(1),
    track = tautulliRow(2)
  assert.equal(movie.media_index, "")
  assert.equal(movie.parent_media_index, "")
  assert.equal(episode.parent_media_index, "0")
  assert.equal(episode.media_index, "2")
  assert.equal(track.media_type, "track")
  assert.equal(typeof movie.row_id, "number")
  assert.equal(typeof episode.row_id, "string")
  assert.equal(movie.user_id, "9001")
  assert.equal(episode.user_id, 42)
  const page = tautulliPage({ count: 2500, deleted: [1] }, 1000)
  assert.equal(page.recordsFiltered, 2499)
  assert.equal(Number(page.data[0].row_id), 1002)
})

test("the enclosing wait deadline bounds a stalled request body", async () => {
  const server = http.createServer((req, res) => {
    res.writeHead(200, { "Content-Type": "application/json" })
    res.write('{"status":')
  })
  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve))
  try {
    const outcome = await Promise.race([
      until(deadline => request(`http://127.0.0.1:${server.address().port}`, {}, 15000, deadline), 0.03).then(
        () => "unexpected success",
        error => error.name
      ),
      new Promise(resolve => setTimeout(() => resolve("outer deadline was ignored"), 250)),
    ])
    assert.match(outcome, /TimeoutError|AbortError/)
  } finally {
    server.closeAllConnections()
    await new Promise(resolve => server.close(resolve))
  }
})

test("restart health waits retain the import deadline", async () => {
  const server = http.createServer((req, res) => {
    res.writeHead(200, { "Content-Type": "application/json" })
    res.write('{"status":')
  })
  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve))
  try {
    const outcome = await Promise.race([
      until(
        deadline =>
          until(
            healthDeadline => request(`http://127.0.0.1:${server.address().port}`, {}, 15000, healthDeadline),
            300,
            deadline
          ),
        0.03
      ).then(
        () => "unexpected success",
        error => error.name
      ),
      new Promise(resolve => setTimeout(() => resolve("restart reset the deadline"), 250)),
    ])
    assert.match(outcome, /TimeoutError|AbortError/)
  } finally {
    server.closeAllConnections()
    await new Promise(resolve => server.close(resolve))
  }
})
