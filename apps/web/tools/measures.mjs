import { readFileSync, writeFileSync } from 'node:fs';
import { parse } from 'yaml';

const [input, output] = process.argv.slice(2);
const { measures } = parse(readFileSync(input, 'utf8'));
writeFileSync(output, `export const MEASURES = [\n${measures.map((m) => `  '${m}',`).join('\n')}\n] as const;\n`);
