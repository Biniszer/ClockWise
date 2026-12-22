import { readFileSync } from "node:fs";
import { parse, parseAllDocuments } from "yaml";

const units = { Ki: 2 ** 10, Mi: 2 ** 20, Gi: 2 ** 30, K: 1e3, M: 1e6, G: 1e9 };
const bytes = (quantity) => {
  const [, number, unit = ""] = /^([\d.]+)([A-Za-z]*)$/.exec(String(quantity)) ?? [];
  if (number === undefined || (unit && !(unit in units))) throw new Error(`unknown memory quantity ${quantity}`);
  return Number(number) * (units[unit] ?? 1);
};
const mib = (b) => `${Math.round(b / units.Mi)}Mi`;

const budget = process.argv[2] ? bytes(process.argv[2]) : undefined;

const linkerd = parse(readFileSync(new URL("./linkerd.yaml", import.meta.url), "utf8"));
const proxyMemory = linkerd?.proxy?.resources?.memory?.limit;
if (!proxyMemory) {
  console.error("linkerd.yaml: proxy.resources.memory.limit is required");
  process.exit(1);
}
const podAnnotations = (doc) => (doc.kind === "postgresql" ? doc.spec?.podAnnotations : doc.spec?.template?.metadata?.annotations) ?? {};
const meshProxy = (doc) => ({
  doc,
  c: { name: "linkerd-proxy", resources: { limits: { memory: podAnnotations(doc)["config.linkerd.io/proxy-memory-limit"] ?? proxyMemory } } },
  counted: true,
});

const podSpec = (doc) =>
  doc.kind === "CronJob" ? doc.spec?.jobTemplate?.spec?.template?.spec
  : doc.kind === "Pod" ? doc.spec
  : doc.kind === "EnvoyProxy" ? doc.spec?.provider?.kubernetes?.envoyDeployment?.patch?.value?.spec?.template?.spec
  : doc.spec?.template?.spec;

const docs = parseAllDocuments(readFileSync(0, "utf8")).map((d) => d.toJS()).filter(Boolean);
const workloads = docs.filter((doc) => ["Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob", "Pod", "EnvoyProxy"].includes(doc.kind));

if (!workloads.length) {
  console.error("no workloads in the rendered chart");
  process.exit(1);
}

const containers = workloads.flatMap((doc) => {
  const spec = podSpec(doc) ?? {};
  const longRunning = ["Deployment", "StatefulSet", "DaemonSet", "EnvoyProxy"].includes(doc.kind);
  const meshed = doc.metadata?.labels?.["linkerd.io/control-plane-component"] === undefined;
  return [
    ...(spec.initContainers ?? []).map((c) => ({ doc, c, counted: longRunning && c.restartPolicy === "Always" })),
    ...(spec.containers ?? []).map((c) => ({ doc, c, counted: longRunning })),
    ...(longRunning && meshed ? [meshProxy(doc)] : []),
  ];
});
const postgresDocs = docs.filter((doc) => doc.kind === "postgresql");
const postgres = postgresDocs.map((doc) => ({ doc, c: { name: "postgres", resources: doc.spec?.resources }, counted: true }));
const all = [...containers, ...postgres, ...postgresDocs.map(meshProxy)];
const label = ({ doc, c }) => `${doc.kind}/${doc.metadata.name}: ${c.name}`;

const errors = [];
for (const entry of all) {
  const { limits, requests } = entry.c.resources ?? {};
  if (!limits?.memory) errors.push(`no memory limit: ${label(entry)}`);
  else if (requests?.memory && bytes(requests.memory) > bytes(limits.memory)) errors.push(`memory request above limit: ${label(entry)}`);
}

const total = all.filter((e) => e.counted && e.c.resources?.limits?.memory).reduce((sum, e) => sum + bytes(e.c.resources.limits.memory), 0);
if (budget !== undefined && total > budget) {
  const rows = all.filter((e) => e.counted).map((e) => `  ${mib(bytes(e.c.resources.limits.memory)).padStart(7)}  ${label(e)}`);
  errors.push(`long-running memory limits ${mib(total)} exceed the budget ${mib(budget)}:\n${rows.join("\n")}`);
}

if (errors.length) {
  console.error(errors.join("\n"));
  process.exit(1);
}
console.log(`memory limits of long-running containers: ${mib(total)}${budget === undefined ? "" : ` of ${mib(budget)}`}`);
