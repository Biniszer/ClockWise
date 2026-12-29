import { visibleMenu } from './menu';

describe('visibleMenu', () => {
  it('shows only the employee section without permissions', () => {
    expect(visibleMenu([]).map((s) => s.section)).toEqual(['employee']);
  });

  it('shows only the screens the permissions allow', () => {
    expect(visibleMenu(['report.run']).flatMap((s) => s.items.map((i) => i.screen))).toEqual([2, 3, 4, 5, 6, 22, 18]);
  });
});
