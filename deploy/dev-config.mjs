import { readFileSync } from "node:fs";
import { parse } from "yaml";

const problems = [];
const compose = parse(readFileSync("deploy/compose/compose.yaml", "utf8"));
const redpanda = compose.services.redpanda;
const advertised = /--advertise-kafka-addr=\S*external:\/\/([^:,]+):(\d+)/.exec(redpanda.command.join(" "))?.slice(1);
const published = redpanda.ports.map((p) => p.split(":")).find((p) => p[1] === advertised?.[1]);
if (!advertised || !published || published[0] !== advertised[0]) {
  problems.push(`redpanda advertises ${advertised?.join(":")} but publishes ${published?.join(":")}: clients must reach the advertised address`);
}
const brokers = /KAFKA_BROKERS:-([^"}]+)/.exec(readFileSync("deploy/with-env.sh", "utf8"))?.[1];
if (brokers !== advertised?.join(":")) {
  problems.push(`with-env.sh KAFKA_BROKERS default ${brokers} differs from the advertised ${advertised?.join(":")}`);
}
const proxy = JSON.parse(readFileSync("apps/web/proxy.conf.json", "utf8"));
for (const key of Object.keys(proxy)) {
  if (!/^\/[a-z]+\/v1$/.test(key)) problems.push(`web proxy key ${key} must be /<service>/v1, or it captures web routes`);
}
const accessPaths = /\((roles\|[a-z|-]+)\)/.exec(readFileSync("services/organization/internal/http/router.go", "utf8"))?.[1].split("|") ?? [];
if (!accessPaths.length) problems.push("no access paths found in router.go");
for (const file of ["deploy/compose/envoy/envoy.yaml", "deploy/helm/clockwise/templates/gateway.yaml"]) {
  const routes = readFileSync(file, "utf8");
  for (const path of [...accessPaths.map((p) => `/organization/v1/${p} }`), '/organization/v1/persons/[^/]+/(account|activation-code)(/.*)?"']) {
    if (!routes.includes(path)) problems.push(`${file} does not route ${path} to organization-access (router.go)`);
  }
}
if (problems.length) {
  console.error(problems.join("\n"));
  process.exit(1);
}
