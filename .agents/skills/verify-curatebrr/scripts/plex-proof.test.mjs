// SPDX-License-Identifier: GPL-2.0-or-later

import assert from "node:assert/strict"
import test from "node:test"
import { mkdtempSync, writeFileSync, readFileSync, rmSync } from "node:fs"
import { spawnSync } from "node:child_process"
import { tmpdir } from "node:os"
import path from "node:path"
import { fileURLToPath } from "node:url"

for (const label of ["trunk", "recorder"]) {
  test(`zero session reads are ${label === "trunk" ? "valid for trunk" : "a recorder failure"}`, () => {
    const dir = mkdtempSync(path.join(tmpdir(), "plex-proof-counter-"))
    try {
      const bootstrap = path.join(dir, "clock.mjs")
      writeFileSync(bootstrap, `import {mkdirSync,writeFileSync} from 'node:fs';
        mkdirSync('.evidence/verify',{recursive:true});
        writeFileSync('.evidence/verify/instance.json',JSON.stringify({scratch:process.cwd(),app:{pid:process.pid},revision:'counter-test',dirty:false,evidence:process.cwd()}));
        writeFileSync('upstream-requests.jsonl','');
        let now=0;Date.now=()=>now+=300000;globalThis.setTimeout=fn=>{queueMicrotask(fn);return 0};`)
      const child = spawnSync(process.execPath, ["--import", bootstrap, fileURLToPath(new URL("./plex-proof.mjs", import.meta.url)), "measure", label], { cwd: dir, encoding: "utf8", timeout: 10000 })
      const report = JSON.parse(readFileSync(path.join(dir, `.evidence/plex/perf-${label}.json`), "utf8"))
      assert.equal(report.sessionRequests, 0)
      if (label === "recorder") {
        assert.notEqual(child.status, 0, "an inactive recorder must fail the proof")
        assert.equal(report.requestVerdict, "NOT VERIFIED")
      } else {
        assert.equal(child.status, 0, child.stderr)
        assert.equal(report.requestVerdict, "VERIFIED")
      }
    } finally { rmSync(dir, { recursive: true, force: true }) }
  })
}

test("SQLite observer retries a transient busy result", async () => {
  const { until } = await import("./plex-proof.mjs")
  let reads = 0
  await until(() => {
    if (++reads < 3) throw Object.assign(new Error("database is locked"), { code: "ERR_SQLITE_ERROR", errcode: 5 })
    return true
  }, 1000)
  assert.equal(reads, 3)
  await assert.rejects(until(() => { throw new Error("a different failure") }, 1000), /a different failure/)
})

test("Plexamp fixture matches the production sessionless key set", async () => {
  const { plexampSession } = await import("./plexamp-data.mjs")
  const item = plexampSession()
  const keys = "Genre Media Player User addedAt art duration grandparentArt grandparentGuid grandparentKey grandparentRatingKey grandparentThumb grandparentTitle guid index key lastRatedAt lastViewedAt librarySectionID librarySectionKey librarySectionTitle parentGuid parentIndex parentKey parentRatingKey parentStudio parentThumb parentTitle parentYear ratingCount ratingKey sessionKey skipCount thumb title type updatedAt userRating viewCount viewOffset".split(" ")
  assert.deepEqual(Object.keys(item).sort(), keys.sort())
  assert.equal(item.sessionKey, "39")
  assert.equal(item.ratingKey, "3120")
  assert.equal(item.User.id, "1")
  assert.equal(item.Player.product, "Plexamp")
  assert.equal(Object.hasOwn(item, "Session"), false)
})


test("Plexamp fixture can gain a Session without changing playback identity fields", async () => {
  const { plexampSession } = await import("./plexamp-data.mjs")
  const first = plexampSession()
  const gained = plexampSession({ sessionId: "appeared", offset: 10 })
  assert.equal(gained.Session.id, "appeared")
  assert.equal(gained.sessionKey, first.sessionKey)
  assert.equal(gained.ratingKey, first.ratingKey)
  assert.equal(gained.User.id, first.User.id)
  assert.equal(gained.Player.machineIdentifier, first.Player.machineIdentifier)
})
