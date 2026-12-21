// SPDX-License-Identifier: GPL-2.0-or-later

import assert from "node:assert/strict"
import { spawn } from "node:child_process"
import { once } from "node:events"
import { setTimeout } from "node:timers/promises"
import test from "node:test"
import { waitForExit } from "./watch-proof.mjs"

test("waitForExit waits while the process lives and accepts an exited process", async () => {
  const child = spawn(process.execPath, ["-e", 'setInterval(() => process.stdout.write("alive"), 20)'])
  let done = false
  try {
    await once(child.stdout, "data")
    const waiting = waitForExit(child.pid).then(() => { done = true })
    await setTimeout(150)
    assert.equal(done, false)
    const exited = once(child, "exit")
    child.kill("SIGTERM")
    await exited
    await waiting
    await waitForExit(child.pid)
    assert.equal(done, true)
  } finally { child.kill("SIGKILL") }
})
