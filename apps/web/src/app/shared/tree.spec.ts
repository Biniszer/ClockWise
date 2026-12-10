import { Department } from '../../api/organization';
import { tree } from './tree';

function dept(id: string, name: string, parent: { from: string; parentId: string | null }[]): Department {
  return { id, name, startDate: '2020-01-01', parent, timeZone: [], version: 1 };
}

describe('tree', () => {
  it('nests departments by their parent on the day, sorted by name', () => {
    const departments = [
      dept('w', 'Magazyn', [{ from: '2020-01-01', parentId: 'r' }]),
      dept('r', 'Firma', [{ from: '2020-01-01', parentId: null }]),
      dept('p', 'Produkcja', [
        { from: '2020-01-01', parentId: 'r' },
        { from: '2026-06-01', parentId: 'w' },
      ]),
    ];
    expect(tree(departments, '2026-01-01').map((n) => `${n.depth}${n.name}`)).toEqual([
      '0Firma',
      '1Magazyn',
      '1Produkcja',
    ]);
    expect(tree(departments, '2026-07-01').map((n) => `${n.depth}${n.name}`)).toEqual([
      '0Firma',
      '1Magazyn',
      '2Produkcja',
    ]);
  });
});
