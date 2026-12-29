import { readFileSync } from "node:fs";
import { parseAllDocuments } from "yaml";

const docs = parseAllDocuments(readFileSync(0, "utf8")).map((d) => d.toJS()).filter(Boolean);
const labels = (doc) => (doc.kind === "postgresql" ? { "cluster-name": doc.metadata.name } : doc.spec.template.metadata.labels) ?? {};
const selects = ({ matchLabels = {}, matchExpressions = [] }, pod) =>
  Object.entries(matchLabels).every(([k, v]) => pod[k] === v) &&
  matchExpressions.every(({ key, operator, values }) => {
    if (operator !== "In") throw new Error(`unsupported operator ${operator}`);
    return values.includes(pod[key]);
  });

const policies = docs.filter((doc) => doc.kind === "NetworkPolicy");
const isDefault = ({ spec }) => !Object.keys(spec.podSelector).length;
const workloads = docs.filter((doc) => ["Deployment", "StatefulSet", "DaemonSet", "postgresql"].includes(doc.kind));
const uncovered = workloads
  .filter((doc) => !policies.some((p) => !isDefault(p) && selects(p.spec.podSelector, labels(doc))))
  .map((doc) => `${doc.kind}/${doc.metadata.name}`);
const unused = policies
  .filter((p) => !isDefault(p) && !workloads.some((doc) => selects(p.spec.podSelector, labels(doc))))
  .map((p) => p.metadata.name);

const errors = [];
if (!workloads.length) errors.push("no workloads in the rendered chart");
if (!policies.some((p) => isDefault(p) && p.spec.policyTypes.includes("Ingress") && !p.spec.ingress)) errors.push("no default-deny ingress policy");
if (uncovered.length) errors.push(`workloads without a network policy (D-076):\n${uncovered.join("\n")}`);
if (unused.length) errors.push(`network policies that select no workload:\n${unused.join("\n")}`);
if (errors.length) {
  console.error(errors.join("\n"));
  process.exit(1);
}
console.log(`network policies cover ${workloads.length} workloads`);
