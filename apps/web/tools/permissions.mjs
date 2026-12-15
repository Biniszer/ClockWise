import { readFileSync, writeFileSync } from 'node:fs';
import { parse } from 'yaml';

const [input, output] = process.argv.slice(2);
const { permissions } = parse(readFileSync(input, 'utf8'));
const entries = permissions.map((p) => `  { name: '${p.name}', service: '${p.service}' },`).join('\n');
writeFileSync(output, `export const PERMISSIONS = [\n${entries}\n] as const;\n`);
