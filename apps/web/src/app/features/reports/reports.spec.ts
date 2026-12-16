import { ColumnKind } from '../../../api/reports';
import { ApiProblem } from '../../core/problems';
import { blockedOf } from './exports';
import { Block, insert, parse, removeLast, serialize } from './expression';
import { daysLeft } from './orders';
import { emptyDraft, fromTemplate, toDefinition } from './templates';

describe('expression blocks', () => {
  const blocks: Block[] = [
    {
      kind: 'group',
      items: [
        { kind: 'measure', code: 'worked' },
        { kind: 'operator', op: '-' },
        { kind: 'measure', code: 'absence.sick' },
      ],
    },
    { kind: 'operator', op: '/' },
    { kind: 'number', value: 60 },
  ];

  it('writes the API expression and reads it back', () => {
    expect(serialize(blocks)).toBe('(worked - absence.sick) / 60');
    expect(parse('(worked - absence.sick) / 60')).toEqual(blocks);
    expect(parse('worked*1.5')).toEqual([
      { kind: 'measure', code: 'worked' },
      { kind: 'operator', op: '*' },
      { kind: 'number', value: 1.5 },
    ]);
  });

  it('inserts and removes inside the active group without touching the input', () => {
    const inside = insert(blocks, [0], { kind: 'number', value: 2 });
    expect(serialize(inside)).toBe('(worked - absence.sick 2) / 60');
    expect(serialize(removeLast(inside, [0]))).toBe(serialize(blocks));
    expect(serialize(blocks)).toBe('(worked - absence.sick) / 60');
  });
});

describe('report templates', () => {
  it('builds the definition and reads a saved template back', () => {
    const draft = {
      ...emptyDraft(),
      name: 'Nadgodziny',
      departments: ['d1'],
      columns: [
        { ...emptyDraft().columns[0], label: 'Pracowano' },
        { ...emptyDraft().columns[0], kind: ColumnKind.Expression, label: 'Godziny', blocks: parse('worked / 60') },
      ],
    };
    const definition = toDefinition(draft);
    expect(definition.columns.map((c) => c.id)).toEqual(['c1', 'c2']);
    expect(definition.columns[1].expression).toBe('worked / 60');
    expect(definition.filters.departments).toEqual([{ id: 'd1', subtree: true }]);
    const back = fromTemplate({ id: 't', name: 'Nadgodziny', shared: false, ownerId: 'me', version: 1, definition });
    expect(toDefinition(back)).toEqual(definition);
  });
});

describe('orders and exports', () => {
  it('counts whole days left', () => {
    expect(daysLeft('2026-12-20T12:00:00Z', new Date('2026-12-16T12:00:00Z'))).toBe(4);
    expect(daysLeft('2026-12-01T00:00:00Z', new Date('2026-12-16T12:00:00Z'))).toBe(0);
  });

  it('reads the blocked closings of a refused export', () => {
    const items = [{ employmentId: 'e', personId: 'p', reason: 'changed_after_close' }];
    expect(blockedOf(new ApiProblem(422, 'export_blocked', undefined, 'x', { items }))).toEqual(items);
    expect(blockedOf(new ApiProblem(422, 'validation', undefined, 'x', {}))).toEqual([]);
  });
});
