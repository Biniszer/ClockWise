import { spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const [, , name, image] = process.argv;
const root = fileURLToPath(new URL("..", import.meta.url));

const run = (command, ...args) => {
  const result = spawnSync(command, args, {
    cwd: root,
    encoding: "utf8",
    maxBuffer: 1 << 28,
    stdio: ["ignore", "pipe", "inherit"],
  });
  if (result.status !== 0) {
    console.error(`${command} ${args.join(" ")} failed`);
    process.exit(1);
  }
  return JSON.parse(result.stdout);
};
const syft = (source) => run("tools/run", "syft", "scan", source, "-q", "-o", "cyclonedx-json");
const locks = {
  worktime: () => syft("file:services/worktime/Cargo.lock"),
  web: () => run("pnpm", "--filter", "clockwise", "sbom", "--sbom-format", "cyclonedx", "--lockfile-only", "--prod"),
};

const sbom = syft(`registry:${image}`);
if (locks[name]) {
  const lock = locks[name]();
  const known = new Set(sbom.components.map((component) => component["bom-ref"]));
  sbom.components.push(...lock.components.filter((component) => !known.has(component["bom-ref"])));
  sbom.dependencies = [...(sbom.dependencies ?? []), ...(lock.dependencies ?? []).filter(({ ref }) => !known.has(ref))];
}
console.log(JSON.stringify(sbom));
