import { spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const [, , name, image] = process.argv;
const root = fileURLToPath(new URL("..", import.meta.url));
const locks = { worktime: "services/worktime/Cargo.lock", web: "pnpm-lock.yaml" };

const scan = (source) => {
  const result = spawnSync("tools/run", ["syft", "scan", source, "-q", "-o", "cyclonedx-json"], {
    cwd: root,
    encoding: "utf8",
    maxBuffer: 1 << 28,
    stdio: ["ignore", "pipe", "inherit"],
  });
  if (result.status !== 0) {
    console.error(`syft failed for ${source}`);
    process.exit(1);
  }
  return JSON.parse(result.stdout);
};

const sbom = scan(`registry:${image}`);
if (locks[name]) {
  const lock = scan(`file:${locks[name]}`);
  const known = new Set(sbom.components.map((component) => component["bom-ref"]));
  sbom.components.push(...lock.components.filter((component) => !known.has(component["bom-ref"])));
  sbom.dependencies = [...(sbom.dependencies ?? []), ...(lock.dependencies ?? []).filter(({ ref }) => !known.has(ref))];
}
console.log(JSON.stringify(sbom));
