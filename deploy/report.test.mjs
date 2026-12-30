import { test } from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const script = fileURLToPath(new URL("./report.mjs", import.meta.url));
const run = (release, scan) => {
  const file = join(mkdtempSync(join(tmpdir(), "report-")), "scan.txt");
  if (scan !== undefined) writeFileSync(file, scan);
  const RESULTS = JSON.stringify({ secrets: { result: "success" }, release: { result: release } });
  const result = spawnSync(process.execPath, [script, file], { encoding: "utf8", env: { ...process.env, RESULTS } });
  assert.equal(result.status, 0, result.stderr);
  return result.stdout;
};

test("a green run gives an empty report", () => {
  assert.equal(run("success", "== a\nknown exploited: CVE-1 x 1 -> 2\n"), "");
});

test("the report names the image and only what blocks", () => {
  const report = run("failure", "== a\nhigh or critical with a fix, reported only: 5\n== b\nknown exploited: CVE-1 x 1 -> 2\n== c\npkg  1  2  npm  GHSA-1  High\npkg  1  2  npm  GHSA-2  Medium\n");
  assert.match(report, /- release: failure\n- b: known exploited: CVE-1 x 1 -> 2\n- c: pkg 1 2 npm GHSA-1 High\n\nLogs/);
});

test("a failure before the scan is reported too", () => {
  assert.match(run("failure"), /- release: failure/);
});
