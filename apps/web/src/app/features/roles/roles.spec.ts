import { PERMISSIONS } from '../../../api/permissions';
import { permissionTexts } from './permission-texts';
import { byService, scopeOf } from './roles';

describe('permission catalog', () => {
  it('has a description for exactly every permission of contracts/permissions.yaml', () => {
    expect(Object.keys(permissionTexts).sort()).toEqual(PERMISSIONS.map((p) => p.name).sort());
  });

  it('groups every permission once by service', () => {
    expect(byService().flatMap((g) => g.names)).toHaveLength(PERMISSIONS.length);
  });
});

describe('scopeOf', () => {
  it('builds department scopes with the subtree flag', () => {
    expect(scopeOf('departments', ['d1', 'd2'], true)).toEqual({
      kind: 'departments',
      departments: [
        { departmentId: 'd1', includeSubtree: true },
        { departmentId: 'd2', includeSubtree: true },
      ],
    });
    expect(scopeOf('organization', [], false)).toEqual({ kind: 'organization' });
  });
});
