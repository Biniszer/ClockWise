import { readFileSync } from "node:fs";
import { parseAllDocuments, parseDocument } from "yaml";

const docs = parseAllDocuments(readFileSync(0, "utf8")).map((d) => d.toJS()).filter(Boolean);

const postgres = docs.find((doc) => doc.kind === "postgresql");
const parameters = postgres?.spec?.postgresql?.parameters ?? {};
const max = postgres && parameters.max_connections !== undefined ? Number(parameters.max_connections) : undefined;
const reserved = parameters.superuser_reserved_connections !== undefined ? Number(parameters.superuser_reserved_connections) : 3;

const containersOf = (doc) => doc.spec?.template?.spec?.containers ?? [];
const pods = (doc) => {
  const replicas = doc.spec?.replicas ?? 1;
  const maxSurge = doc.spec?.strategy?.rollingUpdate?.maxSurge;
  const surge = doc.spec?.strategy?.type === "Recreate" ? 0
    : typeof maxSurge === "number" ? maxSurge
    : /^\d+(?:\.\d+)?%$/.test(String(maxSurge)) ? Math.ceil((replicas * Number(String(maxSurge).slice(0, -1))) / 100)
    : Math.ceil(replicas * 0.25);
  return replicas + surge;
};

const errors = [];
const rows = [];
let total = 0;
const contribute = (budget, doc, container) => {
  const count = pods(doc);
  const share = budget * count;
  total += share;
  rows.push(`  ${String(share).padStart(4)}  Deployment/${doc.metadata?.name}: ${container} (${budget} x ${count})`);
};

for (const doc of docs.filter((d) => d.kind === "Deployment")) {
  for (const container of containersOf(doc)) {
    if (!container.env?.some((env) => env.name === "DATABASE_URL")) continue;
    const budget = container.env.find((env) => /^[A-Z_]+_DB_CONNECTIONS_MAX$/.test(env.name))?.value;
    const label = `Deployment/${doc.metadata?.name}: ${container.name}`;
    if (budget === undefined) errors.push(`no *_DB_CONNECTIONS_MAX: ${label}`);
    else contribute(Number(budget), doc, container.name);
  }
}

const zitadel = docs.find((doc) => doc.kind === "Deployment" && containersOf(doc).some((container) => container.name === "zitadel"));
const configMap = docs.find((doc) => doc.kind === "ConfigMap" && doc.data?.["zitadel-config-yaml"] !== undefined);
const config = configMap ? parseDocument(configMap.data["zitadel-config-yaml"]).toJS() : undefined;
const openConns = config?.Database?.Postgres?.MaxOpenConns;
if (openConns === undefined) errors.push("no Database.Postgres.MaxOpenConns in zitadel-config-yaml");
else if (zitadel) contribute(Number(openConns), zitadel, "zitadel");

if (max === undefined) errors.push("no max_connections in the postgresql resource");

if (errors.length) {
  console.error(errors.join("\n"));
  process.exit(1);
}

const reserve = reserved + 10;
const peak = total + reserve;
if (peak > max) {
  console.error(`postgres connections at rollout peak ${peak} exceed max_connections ${max}:\n${rows.join("\n")}\n  ${String(reserve).padStart(4)}  reserve (${reserved} superuser + 10)`);
  process.exit(1);
}
console.log(`postgres connections at rollout peak: ${peak} of ${max}`);