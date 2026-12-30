import { test } from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const script = fileURLToPath(new URL("./kev.mjs", import.meta.url));
const run = (input) => spawnSync(process.execPath, [script], { encoding: "utf8", input });
const match = (id, knownExploited, versions = ["2"]) => ({
  vulnerability: { id, severity: "Critical", fix: { state: versions.length > 0 ? "fixed" : "not-fixed", versions }, knownExploited },
  artifact: { name: "brotli", version: "1" },
});

test("a critical vulnerability outside the KEV list is only reported", () => {
  const result = run(JSON.stringify({ matches: [match("CVE-1")] }));
  assert.equal(result.status, 0);
  assert.match(result.stdout, /reported only: 1/);
});

test("a known exploited vulnerability blocks, also without a fix", () => {
  for (const versions of [["2"], []]) {
    const result = run(JSON.stringify({ matches: [match("CVE-2", [{ cve: "CVE-2" }], versions)] }));
    assert.equal(result.status, 1);
    assert.match(result.stdout, /known exploited: CVE-2 brotli 1/);
  }
});

test("a scan without a result is an error", () => {
  assert.notEqual(run("").status, 0);
});
