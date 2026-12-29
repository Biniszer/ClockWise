import { test } from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { cpSync, mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const digest = `sha256:${"a".repeat(64)}`;

const verify = (release, { signed = true, revision = "abcdef1234" } = {}) => {
  const dir = mkdtempSync(join(tmpdir(), "release-verify-"));
  mkdirSync(join(dir, "deploy"));
  mkdirSync(join(dir, "tools"));
  cpSync(fileURLToPath(new URL("./release-verify.sh", import.meta.url)), join(dir, "deploy/release-verify.sh"));
  writeFileSync(
    join(dir, "tools/run"),
    `#!/usr/bin/env bash
echo "$*" >>"${dir}/calls"
case "$1 $2" in
  "oras resolve") echo ${digest} ;;
  "oras manifest") echo ${revision} ;;
  "cosign verify") exit ${signed ? 0 : 1} ;;
esac
`,
    { mode: 0o755 },
  );
  writeFileSync(join(dir, "calls"), "");
  const result = spawnSync(join(dir, "deploy/release-verify.sh"), [release], { encoding: "utf8" });
  return { ...result, calls: readFileSync(join(dir, "calls"), "utf8") };
};

test("a signed commit release resolves to its digest", () => {
  const result = verify("sha-abcdef1");
  assert.equal(result.status, 0, result.stderr);
  assert.equal(result.stdout.trim(), `ghcr.io/biniszer/clockwise-release@${digest}`);
  assert.match(result.calls, /cosign verify \S+@sha256:a+ --certificate-identity-regexp \S*images\\\.yml@refs\/heads\/\(main\|release/);
});

test("a version needs the signature of release.yml on its own tag", () => {
  const result = verify("1.2.3");
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.calls, /--certificate-identity \S+\/release\.yml@refs\/tags\/v1\.2\.3 /);
});

test("an artifact without a valid signature is refused", () => {
  const result = verify("1.2.3", { signed: false });
  assert.equal(result.status, 1);
  assert.equal(result.stdout, "");
  assert.match(result.stderr, /no valid signature/);
});

test("a signed release of another commit under this tag is refused", () => {
  const result = verify("sha-abcdef1", { revision: "1111111111" });
  assert.equal(result.status, 1);
  assert.equal(result.stdout, "");
});

test("a branch name is refused before the registry is asked", () => {
  const result = verify("main");
  assert.equal(result.status, 1);
  assert.equal(result.calls, "");
});

test("the installer refuses latest", () => {
  const result = spawnSync(fileURLToPath(new URL("./k8s-install.sh", import.meta.url)), [], {
    encoding: "utf8",
    env: { ...process.env, KUBECONFIG: "/dev/null", RELEASE: "latest" },
  });
  assert.equal(result.status, 1);
  assert.match(result.stderr, /RELEASE must be X\.Y\.Z or sha-<commit>/);
});
