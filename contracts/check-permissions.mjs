// Validates permissions.yaml: unique names, known services, name pattern.
import { readFileSync } from "node:fs";
import { parse } from "yaml";

const SERVICES = new Set(["organization", "attendance", "schedules", "absences", "worktime", "reports"]);
const NAME = /^[a-z_]+(\.[a-z_]+)+$/;

const file = new URL("./permissions.yaml", import.meta.url);
const { permissions } = parse(readFileSync(file, "utf8"));
const errors = [];
const seen = new Set();
for (const p of permissions ?? []) {
  if (!NAME.test(p.name ?? "")) errors.push(`invalid name: ${p.name}`);
  if (seen.has(p.name)) errors.push(`duplicate name: ${p.name}`);
  seen.add(p.name);
  if (!SERVICES.has(p.service)) errors.push(`${p.name}: unknown service: ${p.service}`);
  if (!p.description) errors.push(`${p.name}: missing description`);
}
if (!permissions?.length) errors.push("no permissions");
if (errors.length) {
  console.error(errors.join("\n"));
  process.exit(1);
}
