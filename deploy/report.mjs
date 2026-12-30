import { existsSync, readFileSync } from "node:fs";

const failed = Object.entries(JSON.parse(process.env.RESULTS)).filter(([, { result }]) => result !== "success");
if (failed.length > 0) {
  const lines = failed.map(([job, { result }]) => `- ${job}: ${result}`);
  const scan = process.argv[2];
  let source = "";
  for (const line of failed.some(([job]) => job === "release") && existsSync(scan) ? readFileSync(scan, "utf8").split("\n") : []) {
    if (line.startsWith("== ")) source = line.slice(3);
    else if (/^known exploited: |\b(High|Critical)\b|^no scan result/.test(line)) lines.push(`- ${source}: ${line.trim().replace(/\s+/g, " ")}`);
  }
  const run = "actions/workflows/security.yml";
  console.log(`${lines.join("\n")}\n\nLogs: ${process.env.GITHUB_SERVER_URL}/${process.env.GITHUB_REPOSITORY}/${run}`);
}
