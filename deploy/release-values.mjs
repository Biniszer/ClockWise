import { readFileSync } from "node:fs";
import { parse, stringify } from "yaml";

const [, , tag, built, all, previous] = process.argv;

const fail = (message) => {
  console.error(message);
  process.exit(1);
};

const names = (list) => list.split(",").filter(Boolean);

const tagPattern = /^sha-[0-9a-f]{7,40}$/;

if (!tagPattern.test(tag)) fail(`release tag must be sha-<commit> (D-068), got ${JSON.stringify(tag)}`);

const builtNames = names(built);
const allNames = names(all);
if (allNames.length === 0) fail("no images given");
for (const name of builtNames) {
  if (!allNames.includes(name)) fail(`${name} is not in the image list (${allNames.join(", ")})`);
}

const previousTags = {};
if (previous !== undefined && previous !== "-") {
  const doc = parse(readFileSync(previous, "utf8"));
  const tags = doc?.images?.tags;
  if (tags === undefined || typeof tags !== "object") fail(`no images.tags in ${previous}`);
  for (const [name, value] of Object.entries(tags)) {
    if (!tagPattern.test(String(value))) fail(`${previous} has a tag outside sha-<commit> for ${name}: ${JSON.stringify(value)}`);
    previousTags[name] = String(value);
  }
}

const tags = {};
const missing = [];
for (const name of allNames) {
  if (builtNames.includes(name)) tags[name] = tag;
  else if (previousTags[name] !== undefined) tags[name] = previousTags[name];
  else missing.push(name);
}
if (missing.length > 0) fail(`no tag for ${missing.join(", ")}: the first manifest needs a full build`);

console.log(stringify({ images: { tags } }));