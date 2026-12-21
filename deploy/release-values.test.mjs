import { test } from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { parse, stringify } from "yaml";

const script = fileURLToPath(new URL("./release-values.mjs", import.meta.url));
const run = (args) => spawnSync(process.execPath, [script, ...args], { encoding: "utf8" });

const all = "organization,attendance,schedules,absences,reports,worktime,web";
const tag = "sha-abcdef1";
const oldTag = "sha-1111111";

const previousFile = (doc) => {
  const dir = mkdtempSync(join(tmpdir(), "release-values-"));
  const file = join(dir, "release.yaml");
  writeFileSync(file, stringify(doc));
  return file;
};

const allOld = Object.fromEntries(all.split(",").map((name) => [name, oldTag]));

test("no previous manifest and a full build gives every image the new tag", () => {
  const result = run([tag, all, all]);
  assert.equal(result.status, 0);
  const tags = parse(result.stdout).images.tags;
  assert.deepEqual(tags, Object.fromEntries(all.split(",").map((name) => [name, tag])));
});

test("the previous manifest supplies tags for images that were not built", () => {
  const result = run([tag, "web", all, previousFile({ images: { tags: allOld } })]);
  assert.equal(result.status, 0);
  const tags = parse(result.stdout).images.tags;
  assert.equal(tags.web, tag);
  for (const name of ["organization", "attendance", "schedules", "absences", "reports", "worktime"]) {
    assert.equal(tags[name], oldTag);
  }
});

test("no previous manifest and a partial build fails", () => {
  const result = run([tag, "web", all]);
  assert.equal(result.status, 1);
  assert.ok(result.stderr.includes("no tag for organization"));
});

test("an image outside the list fails", () => {
  const result = run([tag, "web,kiosk", all]);
  assert.equal(result.status, 1);
  assert.ok(result.stderr.includes("kiosk is not in the image list"));
});

test("a tag outside sha-<commit> fails", () => {
  const result = run(["main", all, all]);
  assert.equal(result.status, 1);
  assert.ok(result.stderr.includes("must be sha-<commit>"));
});

test("a previous manifest without images.tags fails", () => {
  const result = run([tag, all, all, previousFile({})]);
  assert.equal(result.status, 1);
  assert.ok(result.stderr.includes("no images.tags"));
});

test("a previous manifest with a tag outside sha-<commit> fails", () => {
  const result = run([tag, "web", all, previousFile({ images: { tags: { ...allOld, attendance: "main" } } })]);
  assert.equal(result.status, 1);
  assert.ok(result.stderr.includes("attendance"));
});