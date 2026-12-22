// SPDX-License-Identifier: GPL-2.0-or-later

import { readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"

export default async function ({ api, assert, page, appURL, origin, upstream, until, restart }) {
  const movie = { tmdbId: 81011, title: "New Snow", year: 2024 }
  const added = { ...movie, id: 9041, monitored: true, hasFile: false }
  upstream.route("GET /tmdb/3/movie/81011", 200, { id: movie.tmdbId, title: movie.title, original_language: "en" })
  upstream.route("GET /radarr/api/v3/movie/lookup", 200, [movie])
  upstream.route("GET /radarr/api/v3/movie", 200, [])
  const add = "POST /radarr/api/v3/movie"
  upstream.route(add, 201, added)
  const run = JSON.parse(readFileSync(".evidence/verify/instance.json", "utf8"))
  const file = join(run.scratch, "routes.json")
  const routes = JSON.parse(readFileSync(file, "utf8"))
  routes[add].delayMs = 60000
  writeFileSync(file, JSON.stringify(routes))
  const writes = () => upstream.requests().filter(r => r.method !== "GET" && r.path.includes("arr/"))

  const login = { username: "casey", password: "fixture-only-password" }
  const created = await api("POST", "/api/auth/requesters", { ...login, movies: true, enabled: true })
  assert.equal(created.status, 201)
  const requester = await page.context().browser().newContext()
  try {
    const submit = async (path, data, status = 200) => {
      const res = await requester.request.post(appURL + path, { data, headers: { Origin: origin } })
      assert.equal(res.status(), status)
      return res.json()
    }
    await submit("/auth/sign-in", login)
    const deliver = () => submit("/api/household/requests", { submissionId: "replay", titleId: movie.tmdbId, kind: "movie" })
    const first = await deliver()
    const { id } = first[0]
    assert.ok(id)
    assert.deepEqual(first, [{ id, titleId: movie.tmdbId, title: movie.title, kind: "movie", status: "pending" }])
    assert.deepEqual(await deliver(), first)
    assert.equal(writes().length, 0)

    const path = `/api/requests/approvals/${id}/approve`
    const approve = () => api("POST", path, { revision: 1, reason: "private" })
    const inflight = approve().then(r => r.status, () => "lost")
    await until(() => writes().length === 1, "no add received by Radarr")
    await restart({ crash: true })
    assert.equal(await inflight, "lost")
    assert.deepEqual(await deliver(), first)
    assert.equal((await approve()).status, 409)
    assert.equal(writes().length, 1)
    assert.deepEqual(await deliver(), first)
    await submit(path, { revision: 1 }, 403)

    upstream.route("GET /radarr/api/v3/movie?tmdbId=81011", 200, [added])
    upstream.route("GET /radarr/api/v3/movie/lookup", 200, [added])
    const recovered = await approve()
    assert.equal(recovered.status, 200)
    assert.equal(recovered.json.state, "approved")
    assert.deepEqual(await deliver(), [{ ...first[0], status: "approved" }])
    assert.equal((await approve()).status, 200)
    assert.deepEqual(writes().map(r => [r.method, r.path, JSON.parse(r.body).tmdbId]), [["POST", "/radarr/api/v3/movie", movie.tmdbId]])
  } finally {
    await requester.close()
  }
}
