import { visibleMenu } from './menu';

describe('visibleMenu', () => {
  it('shows only the employee section without permissions', () => {
    expect(visibleMenu([]).map((s) => s.section)).toEqual(['employee']);
  });

  it('hides screens that are not ready', () => {
    expect(visibleMenu(['report.run']).flatMap((s) => s.items.map((i) => i.screen))).toEqual([2, 3, 4, 18]);
  });
});
