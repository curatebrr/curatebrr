// SPDX-License-Identifier: GPL-2.0-or-later

export default async function ({ page, navigate, capture, api, assert, until }) {
  const plays = async () => (await api("GET", "/api/plays")).json.items
  await until(async () => (await plays()).filter(p => p.libraryId).length === 3, "startup library lookup")
  const rows = await plays()
  assert.equal(rows.length, 4)
  for (const play of rows) {
    const expected = play.nativeItemId === "99" ? [null, null] : play.serverKind === "plex" ? ["7", "Music"] : ["movies", "Movies"]
    assert.deepEqual([play.libraryId, play.libraryName], expected)
  }
  const stats = (await api("GET", "/api/stats/watch")).json
  assert.equal(stats.plays, 4)
  assert.deepEqual(stats.leaderboards.libraries.map(row => [row.serverKind, row.name, row.plays]), [
    ["plex", "Music", 2], ["plex", null, 1], ["silo", "Movies", 1],
  ])
  await navigate("Play stats")
  const board = page.getByRole("region", { name: "Most active libraries" })
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
    for (const name of ["Music Plex", "Movies Silo", "Unknown library Plex"]) await board.getByText(name, { exact: true }).waitFor()
    await capture(`libraries-${width}`, "Two Plex music plays, one Silo movie and one removed Plex item.", board)
  }
}
