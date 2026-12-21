// SPDX-License-Identifier: GPL-2.0-or-later

// After `fixture managed-title`, `fixture title-watch` and
// `python3 .agents/skills/verify-curatebrr/scripts/title-watch-person-seed.py`, join Mara (Silo)
// and Theo (Plex Video) into one person through the owner's API, as people.mjs does, then read the
// Existing movie, Signal lost and Known artist title pages. Watched must list the person once under
// the person's name with each media server, leave the 60-second plays out, keep Lu on their own row, and
// agree with Play stats and History for the same title. Brief movie, whose one play is short, keeps the
// History link and says the play is hidden. Run it after title-watch: joining renames rows.
export default async function ({ page, origin, capture, api, upstream, assert }) {
  upstream.route("GET /radarr/api/v3/movie/lookup", 200, [
    { id: 9001, tmdbId: 70001, title: "Existing movie", titleSlug: "existing-movie", year: 2026, hasFile: true },
    { id: 9002, tmdbId: 70002, title: "Brief movie", titleSlug: "brief-movie", year: 2026, hasFile: true },
  ])
  const season = seasonNumber => ({ seasonNumber, monitored: true, statistics: { episodeFileCount: 10, episodeCount: 10, totalEpisodeCount: 10 } })
  upstream.route("GET /sonarr/api/v3/series/lookup", 200, [{ id: 3, tvdbId: 1234, title: "Signal lost", year: 2024, titleSlug: "signal-lost", seasons: [season(1), season(2)] }])
  const artist = { id: 7, foreignArtistId: "5b11f4ce-a62d-471e-81fc-a69a8278c7da", artistName: "Known artist", monitored: false }
  upstream.route("GET /lidarr/api/v1/artist/lookup", 200, [artist])
  upstream.route("GET /lidarr/api/v1/artist", 200, [artist])
  upstream.route("GET /lidarr/api/v1/album", 200, [{ id: 21, artistId: 7, foreignAlbumId: "first-light", title: "First light" }])
  upstream.route("GET /lidarr/api/v1/track", 200, [])
  const before = upstream.requests().length
  const viewers = (await api("GET", "/api/viewers")).json.items
  const mara = viewers.find(v => v.serverKind === "silo" && v.name === "Mara")
  const theo = viewers.find(v => v.serverKind === "plex" && v.name === "Theo")
  assert(mara && theo, "the fixture has Mara on Silo and Theo on Plex Video")
  let person = (await api("GET", "/api/people")).json.items.find(p => p.name === "Mara Okafor")
  if (!person) {
    const joined = await api("POST", "/api/people", { name: "Mara Okafor", viewers: [mara.id, theo.id] })
    assert.equal(joined.status, 201, joined.text)
    person = joined.json
  }

  const watched = () => page.locator("article.title-page").getByRole("region", { name: /^(Watched|Played)$/ })
  const summary = async () => (await watched().locator("dl").first().innerText()).replace(/\s+/g, " ")
  const stats = (await api("GET", "/api/stats/watch?period=all")).json
  const results = {}
  for (const [path, key, kind, statsMatch] of [
    ["/movie/70001", "movie:70001", "movie", t => t.tmdbId === 70001],
    ["/tv/1234", "series:1234", "series", t => t.tvdbId === 1234],
  ]) {
    const [type, id] = key.split(":")
    const title = (await api("GET", `/api/titles/${type}/${id}/watch`)).json
    const history = (await api("GET", `/api/plays?title=${encodeURIComponent(key)}`)).json
    const historyAll = (await api("GET", `/api/plays?title=${encodeURIComponent(key)}&short=show`)).json
    const top = stats.topTitles.find(statsMatch)
    const popular = Object.values(stats.leaderboards.popular).flat().find(statsMatch)
    results[key] = {
      title: { plays: title.plays, users: title.viewers.length, viewers: title.viewers.map(v => [v.key, v.name, v.plays, v.servers.map(s => s.name ?? s.kind)]) },
      stats: { plays: top?.plays, people: top?.people ?? popular?.people, popularPeople: popular?.people },
      history: { total: history.total, shortPlays: history.shortPlays, withShort: historyAll.total },
    }
    console.log(key, JSON.stringify(results[key]))
    assert.equal(title.viewers.length, 1, `${key}: the person is listed once`)
    assert.equal(title.viewers[0].key, `person:${person.id}`)
    assert.equal(title.viewers[0].name, "Mara Okafor")
    assert.equal(title.viewers[0].latest.viewerName, history.items[0].viewerName)
    assert.equal(title.plays, history.total, `${key}: Watched plays match History`)
    assert.equal(title.plays, top.plays, `${key}: Watched plays match Play stats`)
    assert.equal(history.shortPlays, 1, `${key}: History hides the 60-second play`)
    assert.equal(historyAll.total, history.total + 1, `${key}: History shows it on request`)

    for (const width of [390, 1440]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
      await page.goto(`${origin}${path}`)
      await watched().getByRole("rowheader", { name: "Mara Okafor" }).waitFor()
      assert.equal(await watched().getByRole("rowheader").count(), 1, "one user row")
      const text = await summary()
      assert.match(text, new RegExp(`Plays ${title.plays} Users 1 `), text)
      if (kind === "movie") {
        const details = watched().locator(".watched-units")
        await details.locator("summary").click()
        assert.deepEqual(await details.getByText(/^(Theo|Mara)$/).allTextContents(), ["Theo", "Mara"])
      }
      await capture(`watched-${kind}-${width}`, `${key} Watched: Mara Okafor once, ${title.plays} plays, Plex and Silo, no 60-second play`, watched())
    }
  }

  const artistWatch = (await api("GET", `/api/titles/artist/${artist.foreignArtistId}/watch`)).json
  console.log("artist", JSON.stringify(artistWatch.viewers.map(v => [v.key, v.name, v.plays, v.servers.map(s => s.name ?? s.kind)])))
  assert.deepEqual(artistWatch.viewers.map(v => v.name), ["Mara Okafor", "Lu"], "Lu, outside any person, keeps their own row")
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
    await page.goto(`${origin}/artist/${artist.foreignArtistId}`)
    await watched().getByRole("rowheader", { name: "Lu" }).waitFor()
    await watched().getByRole("rowheader", { name: "Mara Okafor" }).waitFor()
    await capture(`played-artist-${width}`, "Known artist Played: Mara Okafor as one person, Lu unchanged", watched())
  }

  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto(`${origin}/movie/70001`)
  await watched().getByRole("link", { name: "All plays in History", exact: true }).click()
  await page.getByText(`${results["movie:70001"].history.total} plays`, { exact: true }).first().waitFor()
  await page.getByText("1 hidden", { exact: true }).first().waitFor()
  await capture("history-movie-390", `History for Existing movie: ${results["movie:70001"].history.total} plays, 1 short play hidden`)
  await page.locator("label.watch-switch:visible").first().click()
  await page.getByText(`${results["movie:70001"].history.withShort} plays`, { exact: true }).first().waitFor()
  await page.getByText("1 shown", { exact: true }).first().waitFor()
  await capture("history-movie-short-390", `History with short plays shown: ${results["movie:70001"].history.withShort} plays`)

  const brief = (await api("GET", "/api/titles/movie/70002/watch")).json
  const briefHistory = (await api("GET", "/api/plays?title=movie%3A70002")).json
  results["movie:70002"] = { title: { plays: brief.plays, shortPlays: brief.shortPlays, users: brief.viewers.length }, history: { total: briefHistory.total, shortPlays: briefHistory.shortPlays } }
  console.log("movie:70002", JSON.stringify(results["movie:70002"]))
  assert.equal(brief.plays, 0, "Brief movie's only play is short")
  assert.equal(brief.shortPlays, briefHistory.shortPlays, "Watched and History hide the same short play")
  assert.equal(briefHistory.shortPlays, 1)
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto(`${origin}/movie/70002`)
  await watched().getByText("1 short video play is hidden.", { exact: true }).waitFor()
  assert.equal(await watched().getByText("No plays yet.").count(), 0, "Watched does not say there are no plays")
  await capture("watched-short-only-390", "Brief movie Watched: 1 short video play is hidden, All plays in History link", watched())
  await watched().getByRole("link", { name: "All plays in History", exact: true }).click()
  await page.getByText("1 short video play is hidden. Music is never hidden.", { exact: true }).waitFor()
  await capture("history-short-only-390", "History for Brief movie: no plays listed, 1 short play hidden, Show short plays")
  await page.getByRole("button", { name: "Show short plays", exact: true }).click()
  await page.getByText("1 shown", { exact: true }).first().waitFor()
  await page.locator(".history-row").first().waitFor()
  assert.equal(await page.locator(".history-row").count(), 1, "History lists Brief movie's short play")
  await capture("history-short-only-shown-390", "History for Brief movie with short plays shown: the one 60-second play")

  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
    await page.goto(`${origin}/stats?period=all`)
    await page.locator(".stats-body:not(.stale)").waitFor()
    await capture(`stats-top-titles-${width}`, "Play stats All time: Top titles counts", page.locator("section[aria-labelledby=stats-titles]"))
  }
  const writes = upstream.requests().slice(before).filter(r => r.method !== "GET")
  assert.deepEqual(writes, [], "reading Watched wrote to a media server or arr")
  console.log("RESULTS", JSON.stringify(results))
}
