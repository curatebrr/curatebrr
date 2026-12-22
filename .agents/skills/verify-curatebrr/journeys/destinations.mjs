// SPDX-License-Identifier: GPL-2.0-or-later

export default async function ({ api, appURL, upstream, restart, until, wait, assert, page, capture }) {
  const groups = async () => (await api("GET", "/api/groups")).json
  const conns = (await api("GET", "/api/connections")).json
  const id = name => conns.find(c => c.name === name).id
  const silo = id("Silo"),
    plex = id("Plex Video"),
    arr = id("Radarr")
  const pause = async paused => {
    await page.setViewportSize({ width: 1440, height: 900 })
    await page.goto(appURL + "/connections")
    await page.getByRole("button", { name: "Edit Silo", exact: true }).click()
    const dialog = page.getByRole("dialog")
    await dialog.getByRole("checkbox", { name: "Pause", exact: true }).setChecked(paused)
    await dialog.getByRole("button", { name: "Next: select libraries", exact: true }).click()
    await dialog.getByRole("button", { name: "Save connection", exact: true }).click()
    await dialog.waitFor({ state: "hidden" })
    assert.equal((await groups()).settings.connections[silo].paused, paused)
    await capture(paused ? "silo-paused" : "silo-resumed", "Silo pause " + paused)
  }
  const prepare = async () => {
    const { version, settings } = await groups()
    for (const [g, choice] of Object.entries(settings.groups)) {
      choice.enabled = g === "refreshes"
      for (const key in choice.options) choice.options[key] = false
    }
    for (const [c, uses] of Object.entries(settings.connections))
      Object.assign(uses, {
        requests: false,
        playback: false,
        refreshes: [silo, plex, arr].includes(c),
        recentlyAdded: false,
        paused: false,
      })
    const r = await api("PUT", "/api/groups", { version, settings })
    assert.equal(r.status, 200, r.text)
  }
  const movies = [],
    history = [],
    folder = i => "/server/library/Movies/Trace " + i
  const plexPath = "/plex-video/library/sections/movies/refresh",
    siloPath = "/silo/api/v2/scan"
  upstream.route("GET " + plexPath, 200, {})
  upstream.route("GET /plex-video/", 200, {
    MediaContainer: { version: "1.0", machineIdentifier: "verify-video-machine" },
  })
  await prepare()
  await restart()
  await page.reload()
  await wait(600)
  const start = upstream.requests().length
  const attempts = () =>
    upstream
      .requests()
      .slice(start)
      .filter(r => [plexPath, siloPath].includes(r.path))
      .map(r => [r.path, r.query, r.body, r.status])
  const nudge = async () => {
    const response = await fetch(appURL + "/webhooks/arr/" + arr, {
      method: "POST",
      headers: {
        Authorization: "Basic " + Buffer.from("fixture-webhook-user:fixture-webhook-password").toString("base64"),
      },
      body: JSON.stringify({ eventType: "Download" }),
    })
    assert.equal(response.status, 204)
  }
  const send = async i => {
    const movie = {
      id: 9100 + i,
      tmdbId: 88100 + i,
      title: "Trace " + i,
      path: folder(i),
      hasFile: true,
      movieFile: { id: 1200 + i, path: folder(i) + "/movie.mkv", size: 500 },
    }
    movies.push(movie)
    history.push({
      id: 95100 + i,
      movieId: movie.id,
      movie,
      date: new Date().toISOString(),
      eventType: "downloadFolderImported",
      data: { importedPath: movie.movieFile.path },
    })
    upstream.route("GET /radarr/api/v3/movie", 200, movies)
    upstream.route("GET /radarr/api/v3/movie/" + movie.id, 200, movie)
    upstream.route("GET /radarr/api/v3/history/since", 200, history)
    await nudge()
    await until(() => attempts().filter(([path]) => path === plexPath).length >= i, "Plex refresh " + i)
  }
  try {
    await pause(true)
    await send(1)
    await send(2)
    assert.equal(attempts().length, 2)
    await restart()
    assert.equal((await groups()).settings.connections[silo].paused, true)
    await pause(false)
    await nudge()
    await wait(2200)
    assert.equal(attempts().length, 2)
    await send(3)
    await until(() => attempts().length >= 4, "Silo and Plex after resume")
    await restart()
    await wait(2200)
    assert.deepEqual(
      attempts()
        .map(([p]) => p)
        .sort(),
      [plexPath, plexPath, plexPath, siloPath].sort()
    )
    for (let i = 1; i <= 3; i++)
      assert.equal(
        attempts().filter(([p, q]) => p === plexPath && new URLSearchParams(q).get("path") === folder(i)).length,
        1
      )
    assert.equal(JSON.parse(attempts().find(([p]) => p === siloPath)[2]).path, folder(3))
    for (const [path, , , status] of attempts()) assert.equal(status, path === plexPath ? 200 : 202)
  } finally {
    console.log("TRACE", JSON.stringify(attempts()))
  }
}
