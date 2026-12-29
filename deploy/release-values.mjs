import { readFileSync } from "node:fs";
import { join } from "node:path";
import { parse, stringify } from "yaml";

const [, , tag, built, all, builtDigests, previous] = process.argv;

const fail = (message) => {
  console.error(message);
  process.exit(1);
};

const names = (list) => list.split(",").filter(Boolean);

const tagPattern = /^sha-[0-9a-f]{7,40}$/;
const digestPattern = /^sha256:[0-9a-f]{64}$/;

if (!tagPattern.test(tag)) fail(`release tag must be sha-<commit> (D-068), got ${JSON.stringify(tag)}`);

const builtNames = names(built);
const allNames = names(all);
if (allNames.length === 0) fail("no images given");
for (const name of builtNames) {
  if (!allNames.includes(name)) fail(`${name} is not in the image list (${allNames.join(", ")})`);
}

const previousTags = {};
const previousDigests = {};
if (previous !== undefined && previous !== "-") {
  const doc = parse(readFileSync(previous, "utf8"));
  const { tags, digests } = doc?.images ?? {};
  if (tags === undefined || typeof tags !== "object") fail(`no images.tags in ${previous}`);
  for (const [name, value] of Object.entries(tags)) {
    if (!tagPattern.test(String(value))) fail(`${previous} has a tag outside sha-<commit> for ${name}: ${JSON.stringify(value)}`);
    if (!digestPattern.test(String(digests?.[name]))) fail(`${previous} has no sha256 digest for ${name}`);
    previousTags[name] = String(value);
    previousDigests[name] = digests[name];
  }
}

const tags = {};
const digests = {};
const missing = [];
for (const name of allNames) {
  if (builtNames.includes(name)) {
    const digest = readFileSync(join(builtDigests, name), "utf8").trim();
    if (!digestPattern.test(digest)) fail(`the build of ${name} left no sha256 digest, got ${JSON.stringify(digest)}`);
    tags[name] = tag;
    digests[name] = digest;
  } else if (previousTags[name] !== undefined) {
    tags[name] = previousTags[name];
    digests[name] = previousDigests[name];
  } else missing.push(name);
}
if (missing.length > 0) fail(`no tag for ${missing.join(", ")}: the first manifest needs a full build`);

console.log(stringify({ images: { tags, digests } }));