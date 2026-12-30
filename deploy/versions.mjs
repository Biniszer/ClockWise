import { readFileSync } from "node:fs";

const get = async (url, headers = {}) => {
  const response = await fetch(url, { headers, signal: AbortSignal.timeout(20_000) });
  if (!response.ok) throw new Error(`${url}: ${response.status}`);
  return response.json();
};
const github = async (repo) => {
  const headers = process.env.GH_TOKEN ? { authorization: `Bearer ${process.env.GH_TOKEN}` } : {};
  return (await get(`https://api.github.com/repos/${repo}/releases/latest`, headers)).tag_name;
};
const ghcr = async (image) => {
  const { token } = await get(`https://ghcr.io/token?scope=repository:${image}:pull`);
  const { tags } = await get(`https://ghcr.io/v2/${image}/tags/list?n=1000`, { authorization: `Bearer ${token}` });
  return tags.filter((tag) => /^\d+\.\d+-p\d+$/.test(tag)).sort(new Intl.Collator("en", { numeric: true }).compare).at(-1);
};

const install = "deploy/k8s-install.sh";
const values = "deploy/helm/clockwise/values.yaml";
const pins = [
  { name: "Spilo", file: "deploy/images/postgres/Dockerfile", pattern: /spilo-18:(\S+)/g, latest: () => ghcr("zalando/spilo-18") },
  { name: "wal-g", file: "deploy/images/postgres/Dockerfile", pattern: /wal-g\/releases\/download\/v([^/]+)/g, latest: () => github("wal-g/wal-g") },
  { name: "postgres-operator chart", file: install, pattern: /postgres-operator --version (\S+)/g, latest: () => github("zalando/postgres-operator") },
  { name: "Envoy Gateway", file: install, pattern: /envoyproxy\/gateway\S* --version v(\S+)/g, latest: () => github("envoyproxy/gateway") },
  { name: "Linkerd", file: install, pattern: /linkerd\.io\/edge --version 20(\S+)/g, latest: () => github("linkerd/linkerd2") },
  { name: "Zitadel", file: values, pattern: /tag: v(4\S+)/g, latest: () => github("zitadel/zitadel") },
  { name: "wait4x", file: values, pattern: /tag: (3\S+)/g, latest: () => github("wait4x/wait4x") },
  { name: "kubectl", file: "deploy/helm/clockwise/templates/zitadel-setup.yaml", pattern: /kubectl:v(\S+)/g, latest: () => github("kubernetes/kubernetes") },
];

const check = async ({ name, file, pattern, latest }) => {
  const pinned = new Set([...readFileSync(file, "utf8").matchAll(pattern)].map(([, version]) => version));
  if (pinned.size === 0) throw new Error(`no version in ${file}`);
  const newest = (await latest()).replace(/^(v|edge-)/, "");
  return [...pinned].filter((version) => version !== newest).map((version) => `- ${name} ${version} -> ${newest} (${file})`);
};

const results = await Promise.allSettled(pins.map(check));
for (const [index, { status, value, reason }] of results.entries()) {
  if (status === "fulfilled") value.forEach((line) => console.log(line));
  else console.log(`- ${pins[index].name}: not checked, ${reason.message}`);
}
