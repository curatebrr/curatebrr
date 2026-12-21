import assert from "node:assert/strict"
import { spawnSync } from "node:child_process"
import fs from "node:fs"
import os from "node:os"
import path from "node:path"
import test from "node:test"

const script = fs.readFileSync(new URL("./lint-baseline.sh", import.meta.url), "utf8")
const counter = script.split("<<'JS'\n")[1].split("\nJS\n")[0]

test("baseline counter retains unparseable and named findings in both tiers", () => {
  const fixture = fs.mkdtempSync(path.join(os.tmpdir(), "lint-baseline-"))
  try {
    fs.mkdirSync(path.join(fixture, ".evidence/lint"), { recursive: true })
    const findings = [
      ["revive", "var-naming: exported name", "var-naming"],
      ["gocritic", "ifElseChain: rewrite conditional", "ifElseChain"],
      ["gosec", "G115: integer overflow conversion", "G115"],
      ["staticcheck", "unused value (SA4006)", "SA4006"],
    ]
    for (const order of ["unknown-first", "named-first"]) {
      const issues = findings.flatMap(([FromLinter, Text]) => {
        const unknown = { FromLinter, Text: "unexpected diagnostic without a rule name" }
        const named = { FromLinter, Text }
        return order === "unknown-first" ? [unknown, named, unknown, named] : [named, unknown, named, unknown]
      })
      for (const tier of ["base", "diff"]) {
        fs.writeFileSync(path.join(fixture, `.evidence/lint/${tier}.json`), JSON.stringify({ Issues: issues }))
      }
      const result = spawnSync(process.execPath, ["--input-type=module", "-", "fixture-revision"], {
        cwd: fixture,
        input: counter,
        encoding: "utf8",
      })
      assert.equal(result.status, 0, result.stderr)
      const counts = JSON.parse(fs.readFileSync(path.join(fixture, ".evidence/lint/counts.json"), "utf8"))
      assert.equal(counts.revision, "fixture-revision")
      for (const tier of ["base", "diff"]) {
        for (const [linter, , rule] of findings) {
          assert.equal(counts[tier][`${linter}:*`], 2, `${order} ${tier} ${linter}:*`)
          assert.equal(counts[tier][`${linter}:${rule}`], 2, `${order} ${tier} ${linter}:${rule}`)
        }
      }
    }
  } finally {
    fs.rmSync(fixture, { recursive: true, force: true })
  }
})

test("Biome base gate fails develop only on errors and warnings, and only warns on a branch", async () => {
  const { baseGate } = await import("./biome-baseline.mjs")
  const info = { category: "lint/complexity/noUselessFragments", severity: "info" }
  const warning = { category: "lint/suspicious/noDebugger", severity: "warning" }
  const error = { category: "lint/correctness/noUnusedVariables", severity: "error" }
  assert.deepEqual(baseGate([info], true), { failing: [], fail: false })
  assert.deepEqual(baseGate([info, warning, error], true), {
    failing: ["lint/suspicious/noDebugger", "lint/correctness/noUnusedVariables"],
    fail: true,
  })
  assert.deepEqual(baseGate([error], false), { failing: ["lint/correctness/noUnusedVariables"], fail: false })
  assert.deepEqual(baseGate([], true), { failing: [], fail: false })
})
