import { firstValueFrom, of, throwError } from 'rxjs';

import { DefaultService as OrganizationApi } from '../../../api/organization';
import { ApiProblem } from '../../core/problems';
import { ImportStep, requestAccounts } from './import';
import { personsOf } from './people';
import { parseFraction, valueOn } from './person';

const preview = (error: number) => ({
  rows: [{ row: 2, employeeNumber: 'E1', action: error ? 'error' : 'create', changes: [], errors: [] }],
  counts: { create: error ? 0 : 1, update: 0, unchanged: 0, error },
});

describe('parseFraction', () => {
  it('reads fractions and decimals within (0, 1]', () => {
    expect(parseFraction('1/2')).toEqual({ numerator: 1, denominator: 2 });
    expect(parseFraction('0,75')).toEqual({ numerator: 3, denominator: 4 });
    expect(parseFraction('1')).toEqual({ numerator: 1, denominator: 1 });
    expect(parseFraction('3/2')).toBeNull();
    expect(parseFraction('0')).toBeNull();
    expect(parseFraction('abc')).toBeNull();
  });
});

describe('valueOn', () => {
  it('takes the entry in force on the day', () => {
    const axis = [
      { from: '2026-01-01', v: 'a' },
      { from: '2026-06-01', v: 'b' },
    ];
    expect(valueOn(axis, '2026-05-31')?.v).toBe('a');
    expect(valueOn(axis, '2026-06-01')?.v).toBe('b');
  });
});

describe('personsOf', () => {
  it('lists the persons employed in the department by ids', async () => {
    const listPersons = vi.fn(() => of({ items: [{ id: 'p1' }] }));
    const api = {
      listEmployments: () => of({ items: [{ personId: 'p1' }, { personId: 'p1' }] }),
      listPersons,
    } as unknown as OrganizationApi;
    expect(await firstValueFrom(personsOf(api, { kind: 'department', id: 'd1' }, '2026-12-15'))).toEqual([
      { id: 'p1' },
    ]);
    expect(listPersons).toHaveBeenCalledWith({ id: ['p1'] });
  });
});

describe('ImportStep', () => {
  const file = new File(['x'], 'people.csv');

  it('previews, then saves with the acknowledged counts', async () => {
    const send = vi.fn((_: File, acknowledged?: string) =>
      acknowledged ? of({ created: 1, updated: 0, unchanged: 0 }) : of(preview(0)),
    );
    const step = new ImportStep(send);
    step.choose(file);
    await step.check();
    expect(step.preview()?.counts.create).toBe(1);
    await step.save();
    expect(send).toHaveBeenLastCalledWith(file, JSON.stringify(preview(0).counts));
    expect(step.result()?.created).toBe(1);
    expect(step.preview()).toBeNull();
  });

  it('shows the rejected rows of a 422 and drops a preview the server no longer matches', async () => {
    const rejected = new ApiProblem(422, 'unexpected', undefined, 'x', preview(1));
    const step = new ImportStep(() => throwError(() => rejected));
    step.choose(file);
    await step.check();
    expect(step.preview()?.counts.error).toBe(1);

    const changed = new ImportStep((_, ack) =>
      ack ? throwError(() => new ApiProblem(409, 'import_changed', undefined, 'changed')) : of(preview(0)),
    );
    changed.choose(file);
    await changed.check();
    await changed.save();
    expect(changed.error()).toBe('changed');
    expect(changed.preview()).toBeNull();
  });

  it('does not save a preview with errors', async () => {
    const send = vi.fn(() => of(preview(1)));
    const step = new ImportStep(send);
    step.choose(file);
    await step.check();
    await step.save();
    expect(send).toHaveBeenCalledTimes(1);
  });
});

describe('requestAccounts', () => {
  const saved = { created: 1, updated: 0, unchanged: 0, accounts: [{ personId: 'p', login: 'jan' }] };

  it('requests the accounts of a saved import and keeps the import when that fails', async () => {
    const ok = { requestAccounts: () => of({ requested: 1 }) } as unknown as OrganizationApi;
    expect((await firstValueFrom(requestAccounts(ok, saved))).accountsRequested).toBe(1);

    const refused = {
      requestAccounts: () => throwError(() => new ApiProblem(422, 'login_taken', undefined, 'taken')),
    } as unknown as OrganizationApi;
    const out = await firstValueFrom(requestAccounts(refused, saved));
    expect(out.created).toBe(1);
    expect(out.accountsRequested).toBeUndefined();
    expect(out.accountsError).toBeTruthy();
  });
});
