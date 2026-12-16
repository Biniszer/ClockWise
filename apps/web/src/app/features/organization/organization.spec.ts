import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { of, throwError } from 'rxjs';

import { Department, DefaultService as OrganizationApi } from '../../../api/organization';
import { DefaultService as WorktimeApi } from '../../../api/worktime';
import { ApiProblem } from '../../core/problems';
import { SessionStore } from '../../core/session.store';
import { Organization } from './organization';
import { defaultVersion } from './policy-editor';

const root: Department = {
  id: 'root',
  name: 'Firma',
  startDate: '2020-01-01',
  parent: [{ from: '2020-01-01', parentId: null }],
  timeZone: [{ from: '2020-01-01', timeZone: 'Europe/Warsaw' }],
  version: 1,
};

function setup(worktime: Record<string, unknown>, organization: Record<string, unknown> = {}) {
  TestBed.configureTestingModule({
    providers: [
      provideRouter([]),
      {
        provide: SessionStore,
        useValue: { person: () => ({ permissions: ['department.manage', 'policy.configure', 'policy.edit_past'] }) },
      },
      { provide: OrganizationApi, useValue: { listDepartments: () => of([root]), ...organization } },
      {
        provide: WorktimeApi,
        useValue: {
          listPolicies: () => of([{ id: 'pol', name: 'Biuro', status: 'active' }]),
          getPolicy: () =>
            of({
              id: 'pol',
              name: 'Biuro',
              status: 'active',
              versions: [{ validFrom: '2026-01-01', content: defaultVersion }],
            }),
          ...worktime,
        },
      },
    ],
  });
  return TestBed.createComponent(Organization).componentInstance;
}

describe('Organization', () => {
  it('offers to retry the policy when the new department was created without it', async () => {
    const created = { ...root, id: 'new', name: 'Magazyn', parent: [{ from: '2026-12-16', parentId: 'root' }] };
    const assignDepartment = vi
      .fn()
      .mockReturnValueOnce(throwError(() => new Error('down')))
      .mockReturnValueOnce(of([]));
    const page = setup({ assignDepartment }, { createDepartment: () => of(created) });
    const form = document.createElement('form');
    form.innerHTML =
      '<input name="name" value="Magazyn"><input name="startDate" value="2026-12-16"><input name="policy" value="pol">';
    await page.createChild({ preventDefault: () => undefined, target: form } as unknown as Event, root);
    expect(page.retry()?.department.id).toBe('new');
    const pending = page.retry();
    if (pending) {
      await page.assignNew(pending);
    }
    expect(page.retry()).toBeNull();
    expect(assignDepartment).toHaveBeenLastCalledWith({
      id: 'new',
      assignPolicy: { from: root.startDate, policyId: 'pol' },
    });
  });

  it('previews a past version and saves it with the acknowledged impact', async () => {
    const impact = { affectedEmployments: 4, closedPeriods: 1 };
    const addVersion = vi.fn(() => of(impact));
    const page = setup({ addVersion });
    page.pickPolicy('pol');
    await page.save({ content: defaultVersion, validFrom: '2026-01-01' });
    expect(addVersion).toHaveBeenLastCalledWith(expect.objectContaining({ dryRun: true }));
    expect(page.impact()).toEqual(impact);
    await page.confirmVersion();
    expect(addVersion).toHaveBeenLastCalledWith({
      id: 'pol',
      dryRun: undefined,
      newVersion: { content: defaultVersion, validFrom: '2026-01-01', acknowledgedImpact: impact },
    });
  });

  it('shows Labour Code violations next to the fields', async () => {
    const problem = new ApiProblem(422, 'kp_violation', undefined, 'kp', {
      violations: [{ field: 'paidBreak', minimum: 15, actual: 5 }],
    });
    const page = setup({ addVersion: () => throwError(() => problem) });
    page.pickPolicy('pol');
    await page.save({ content: { ...defaultVersion, paidBreak: 5 }, validFrom: '2099-01-01' });
    expect(page.violations().map((v) => v.field)).toEqual(['paidBreak']);
    expect(page.error()).toBe('kp');
  });
});
