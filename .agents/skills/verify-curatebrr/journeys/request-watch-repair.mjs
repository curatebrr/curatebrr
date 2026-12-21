// SPDX-License-Identifier: GPL-2.0-or-later

import { execFileSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
const seed = fileURLToPath(new URL('../scripts/request-watch-seed.py', import.meta.url))

export default async function ({ page, capture, navigate, api, upstream, assert }) {
  execFileSync('python3', [seed, 'complete'])
  await navigate('Requests')
  for (const stage of ['imported', 'confirmed', 'unknown', 'capped']) {
    if (stage !== 'imported') execFileSync('python3', [seed, `repair-${stage}`])
    for (const width of [390, 1440]) {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 900 })
      await page.goto(new URL('/requests', page.url()).href)
      await page.getByRole('heading', { name: 'Requests', exact: true }).waitFor()
      const title = stage === 'imported' || stage === 'confirmed' ? 'Interstellar' : 'Andor'
      const card = page.getByRole('link', { name: `View request: ${title}`, exact: true })
      await card.waitFor()
      const records = (await api('GET', '/api/requests')).json
      assert.equal(records.length, 2)
      const record = records.find(record => record.id === (title === 'Andor' ? 'w7-series' : 'w7-movie'))
      if (stage === 'imported' || stage === 'confirmed') {
        assert.equal(record.progressStatus, stage)
        const expected = stage === 'confirmed' ? ['done', 'done', 'done', 'done', 'done', 'current'] : ['done', 'done', 'done', 'done', '', 'current']
        assert.deepEqual(await card.locator('.request-progress-steps i').evaluateAll(marks => marks.map(mark => mark.className)), expected)
      } else {
        assert.equal(record.watch.watched, 2)
        if (stage === 'unknown') assert(!('total' in record.watch))
        else assert.equal(record.watch.total, 2)
      }
      const expected = stage === 'unknown' ? '2 episodes watched' : 'Watched'
      await card.locator('xpath=..').getByText(expected, { exact: true }).waitFor()
      await capture(`${stage}-grid-${width}`, `${stage}: ${expected}, reached acquisition marks retained`)
      await card.click()
      const timeline = page.locator('.catalog-timeline')
      await timeline.getByText(expected, { exact: true }).waitFor()
      assert.equal(await timeline.locator('.request-watch time').count(), 1)
      await capture(`${stage}-detail-${width}`, `${stage}: ${expected}, viewer and time`, timeline.locator('..'))
    }
  }
  assert((await upstream.requests()).every(request => request.method === 'GET'))
}
