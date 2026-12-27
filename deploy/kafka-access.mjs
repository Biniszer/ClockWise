import { readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";
import { parseAllDocuments } from "yaml";

const table = JSON.parse(readFileSync("contracts/kafka-access.json", "utf8"));
const users = Object.keys(table);
const serviceOf = (name) => name.replace(/-.*/, "");
const envOf = (user) => `${user.toUpperCase().replaceAll("-", "_")}_KAFKA_PASSWORD`;
const topic = new RegExp(`"((?:${[...new Set(users.map(serviceOf))].join("|")})\\.[a-z][a-z-]*)"`, "g");
const sources = (dir) =>
  readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const path = join(dir, e.name);
    if (e.isDirectory()) return ["gen", "target", "tests", "benches", "e2e", "node_modules", "dist"].includes(e.name) ? [] : sources(path);
    return /\.(go|rs)$/.test(e.name) && !e.name.endsWith("_test.go") ? [path] : [];
  });

const problems = [];
const services = readdirSync("services", { withFileTypes: true }).filter((e) => e.isDirectory()).map((e) => e.name);
for (const service of services) {
  const entries = users.filter((u) => serviceOf(u) === service).map((u) => table[u]);
  const access = { write: entries.flatMap((e) => e.write), read: [...new Set(entries.flatMap((e) => e.read))] };
  if (!entries.length) {
    problems.push(`${service}: no entry in contracts/kafka-access.json`);
    continue;
  }
  const used = new Set(sources(join("services", service)).flatMap((f) => [...readFileSync(f, "utf8").matchAll(topic)].map((m) => m[1])));
  const own = (t) => t.startsWith(`${service}.`);
  for (const t of used) {
    if (!access[own(t) ? "write" : "read"].includes(t)) problems.push(`${service} uses ${t} without a ${own(t) ? "write" : "read"} grant`);
  }
  for (const t of access.write) if (access.write.filter((w) => w === t).length > 1) problems.push(`${t} has more than one writer`);
  for (const t of access.write) if (!own(t)) problems.push(`${service} may write ${t}, a topic of another service`);
  for (const t of access.read) if (!used.has(t)) problems.push(`${service} may read ${t} but does not use it`);
  for (const t of access.read) if (!Object.values(table).some((a) => a.write.includes(t))) problems.push(`${service} reads ${t}, which nobody writes`);
}
for (const user of users) if (!services.includes(serviceOf(user))) problems.push(`${user} has grants but is not a service`);

const docs = parseAllDocuments(readFileSync(0, "utf8")).map((d) => d.toJS()).filter(Boolean);
const find = (kind, name) => docs.find((d) => d.kind === kind && d.metadata.name === name);
const expected = JSON.stringify(["admin", ...users].sort());
const passwords = JSON.stringify(Object.keys(find("Secret", "clockwise-kafka")?.stringData ?? {}).sort());
if (passwords !== expected) problems.push(`Secret clockwise-kafka has ${passwords}, the table needs ${expected}`);
const job = (find("Job", "kafka-access")?.spec.template.spec.containers[0].env ?? []).map((e) => e.name);
for (const user of users) if (!job.includes(envOf(user))) problems.push(`Job kafka-access lacks the password of ${user}`);
for (const d of docs.filter((d) => d.kind === "Deployment")) {
  const keys = d.spec.template.spec.containers.flatMap((c) => c.env ?? []).map((e) => e.valueFrom?.secretKeyRef).filter((s) => s?.name === "clockwise-kafka").map((s) => s.key);
  const owner = users.includes(d.metadata.name) ? d.metadata.name : serviceOf(d.metadata.name);
  if (users.includes(owner) ? keys.join() !== owner : keys.length) problems.push(`Deployment ${d.metadata.name} mounts Kafka passwords: ${keys.join() || "none"}`);
}

if (problems.length) {
  console.error(problems.join("\n"));
  process.exit(1);
}
console.log(`kafka access covers ${users.length} users`);
