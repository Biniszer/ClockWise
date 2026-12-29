import { AccessRequest } from '../../api/organization';
import { details } from './access-text';

const names = (id: string) => `<${id}>`;
const lines = (before: object | undefined, after: object | undefined) =>
  details({ before, after } as unknown as AccessRequest, names, names);

describe('details of an access request', () => {
  it('tells what the second administrator approves', () => {
    expect(lines(undefined, { roleId: 'admin', scope: { kind: 'organization' } })).toEqual(['<admin>: organization']);
    expect(
      lines(
        { roleId: 'r', scope: { kind: 'departments', departments: [{ departmentId: 'd', includeSubtree: true }] } },
        { roleId: 'r', scope: { kind: 'organization' } },
      ),
    ).toEqual(['<r>: <d> + → organization']);
    expect(lines({ name: 'R', permissions: ['a', 'b'] }, { name: 'R', permissions: ['b', 'role.manage'] })).toEqual([
      'R',
      '+ role.manage',
      '− a',
    ]);
    expect(lines({ state: 'active', login: 'ola' }, { state: 'pending', login: 'ola' })).toEqual(['ola']);
    expect(lines({ login: 'ola', email: null }, { login: 'ola', email: 'ola@cw' })).toEqual(['ola', '— → ola@cw']);
    expect(lines(undefined, { count: 12 })).toEqual(['people: 12']);
  });
});
