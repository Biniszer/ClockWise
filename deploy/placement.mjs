import { readFileSync } from "node:fs";
import { parseAllDocuments } from "yaml";

const docs = parseAllDocuments(readFileSync(0, "utf8")).map((d) => d.toJS()).filter(Boolean);

const pinned = (doc) => {
  if (doc.kind === "postgresql") return Boolean(doc.spec?.nodeAffinity?.requiredDuringSchedulingIgnoredDuringExecution);
  const spec = doc.kind === "EnvoyProxy"
    ? doc.spec?.provider?.kubernetes?.envoyDeployment?.patch?.value?.spec?.template?.spec
    : doc.spec?.template?.spec;
  return Object.keys(spec?.nodeSelector ?? {}).length > 0;
};

const workloads = docs.filter((doc) => ["Deployment", "StatefulSet", "DaemonSet", "EnvoyProxy", "postgresql"].includes(doc.kind));
const unpinned = workloads.filter((doc) => !pinned(doc)).map((doc) => `${doc.kind}/${doc.metadata.name}`);

if (!workloads.length) {
  console.error("no workloads in the rendered chart");
  process.exit(1);
}
if (unpinned.length) {
  console.error(`workloads without placement (D-062):\n${unpinned.join("\n")}`);
  process.exit(1);
}
console.log(`placement wired for ${workloads.length} workloads`);
