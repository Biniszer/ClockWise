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
const newDigest = `sha256:${"a".repeat(64)}`;
const oldDigest = `sha256:${"b".repeat(64)}`;

const previousFile = (doc) => {
  const dir = mkdtempSync(join(tmpdir(), "release-values-"));
  const file = join(dir, "release.yaml");
  writeFileSync(file, stringify(doc));
  return file;
};

const every = (value) => Object.fromEntries(all.split(",").map((name) => [name, value]));
const allOld = every(oldTag);
const oldDigests = every(oldDigest);

const builtDigests = (digests) => {
  const dir = mkdtempSync(join(tmpdir(), "release-digests-"));
  for (const [name, digest] of Object.entries(digests)) writeFileSync(join(dir, name), `${digest}\n`);
  return dir;
};
const allBuilt = builtDigests(every(newDigest));

test("no previous manifest and a full build gives every image the new tag", () => {
  const result = run([tag, all, all, allBuilt]);
  assert.equal(result.status, 0);
  assert.deepEqual(parse(result.stdout).images, { tags: every(tag), digests: every(newDigest) });
});

test("the previous manifest supplies tags for images that were not built", () => {
  const result = run([tag, "web", all, allBuilt, previousFile({ images: { tags: allOld, digests: oldDigests } })]);
  assert.equal(result.status, 0);
  const { tags, digests } = parse(result.stdout).images;
  assert.equal(tags.web, tag);
  assert.equal(digests.web, newDigest);
  for (const name of ["organization", "attendance", "schedules", "absences", "reports", "worktime"]) {
    assert.equal(tags[name], oldTag);
    assert.equal(digests[name], oldDigest);
  }
});

test("no previous manifest and a partial build fails", () => {
  const result = run([tag, "web", all, allBuilt]);
  assert.equal(result.status, 1);
  assert.ok(result.stderr.includes("no tag for organization"));
});

test("an image outside the list fails", () => {
  const result = run([tag, "web,kiosk", all, allBuilt]);
  assert.equal(result.status, 1);
  assert.ok(result.stderr.includes("kiosk is not in the image list"));
});

test("a tag outside sha-<commit> fails", () => {
  const result = run(["main", all, all, allBuilt]);
  assert.equal(result.status, 1);
  assert.ok(result.stderr.includes("must be sha-<commit>"));
});

test("a previous manifest without images.tags fails", () => {
  const result = run([tag, all, all, allBuilt, previousFile({})]);
  assert.equal(result.status, 1);
  assert.ok(result.stderr.includes("no images.tags"));
});

test("a previous manifest with a tag outside sha-<commit> fails", () => {
  const result = run([tag, "web", all, allBuilt, previousFile({ images: { tags: { ...allOld, attendance: "main" }, digests: oldDigests } })]);
  assert.equal(result.status, 1);
  assert.ok(result.stderr.includes("attendance"));
});

test("a built image with a bad digest fails", () => {
  const result = run([tag, all, all, builtDigests({ ...every(newDigest), web: "sha256:short" })]);
  assert.equal(result.status, 1);
  assert.ok(result.stderr.includes("the build of web left no sha256 digest"));
});

test("a built image without a digest file fails", () => {
  assert.notEqual(run([tag, "web", all, builtDigests({}), previousFile({ images: { tags: allOld, digests: oldDigests } })]).status, 0);
});

test("a previous manifest without digests fails", () => {
  const result = run([tag, "web", all, allBuilt, previousFile({ images: { tags: allOld } })]);
  assert.equal(result.status, 1);
  assert.ok(result.stderr.includes("no sha256 digest"));
});
