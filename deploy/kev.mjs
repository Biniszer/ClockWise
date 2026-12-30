import { readFileSync } from "node:fs";

const input = readFileSync(0, "utf8");
if (input.trim() === "") {
  console.error("no scan result");
  process.exit(1);
}
const { matches } = JSON.parse(input);
const row = ({ vulnerability, artifact }) =>
  `${vulnerability.id} ${artifact.name} ${artifact.version} -> ${vulnerability.fix.versions.join(", ") || "no fix"}`;
const unique = (rows) => [...new Set(rows)];

const exploited = unique(matches.filter(({ vulnerability }) => vulnerability.knownExploited?.length > 0).map(row));
const reported = unique(
  matches
    .filter(({ vulnerability }) => ["High", "Critical"].includes(vulnerability.severity) && vulnerability.fix.state === "fixed")
    .map(({ vulnerability }) => vulnerability.id),
);

console.log(`high or critical with a fix, reported only: ${reported.length}`);
for (const line of exploited) console.log(`known exploited: ${line}`);
if (exploited.length > 0) process.exitCode = 1;
