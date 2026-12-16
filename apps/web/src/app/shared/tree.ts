import { Department } from '../../api/organization';

export interface TreeNode {
  id: string;
  name: string;
  depth: number;
}

export function parentOn(d: Department, day: string): string | null {
  let parent: string | null = null;
  for (const entry of [...d.parent].sort((a, b) => a.from.localeCompare(b.from))) {
    if (entry.from <= day) {
      parent = entry.parentId;
    }
  }
  return parent;
}

export function tree(departments: readonly Department[], day: string): TreeNode[] {
  const children = new Map<string | null, Department[]>();
  const known = new Set(departments.map((d) => d.id));
  for (const d of departments) {
    const parent = parentOn(d, day);
    const key = parent && known.has(parent) ? parent : null;
    children.set(key, [...(children.get(key) ?? []), d]);
  }
  const out: TreeNode[] = [];
  const walk = (parent: string | null, depth: number, seen: Set<string>) => {
    for (const d of [...(children.get(parent) ?? [])].sort((a, b) => a.name.localeCompare(b.name, 'pl'))) {
      if (seen.has(d.id)) {
        continue;
      }
      seen.add(d.id);
      out.push({ id: d.id, name: d.name, depth });
      walk(d.id, depth + 1, seen);
    }
  };
  walk(null, 0, new Set());
  return out;
}
