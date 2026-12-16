import { defaultVersion, diff, flatten, unflatten, violationText } from './policy-editor';

describe('policy editor', () => {
  it('round-trips the equivalent system and the period', () => {
    const v = { ...defaultVersion, system: { equivalent: { maxDaily: 720 } }, period: { months: 3, anchorMonth: 1 } };
    const flat = flatten(v);
    expect(flat['system']).toBe('equivalent');
    expect(flat['equivalentMaxDaily']).toBe(720);
    expect(unflatten(flat)).toEqual({ ...v, closingRequiresHr: false });
    expect(unflatten({ ...flat, system: 'basic' }).system).toBe('basic');
  });

  it('marks the differing parameters', () => {
    const rows = diff(defaultVersion, { ...defaultVersion, paidBreak: 30 });
    expect(rows.filter((r) => r.differs).map((r) => r.key)).toEqual(['paidBreak']);
  });

  it('describes Labour Code limits', () => {
    expect(violationText({ field: 'paidBreak', minimum: 15, actual: 10 })).toContain('15');
    expect(violationText({ field: 'unpaidBreak', minimum: 0, maximum: 60, actual: 90 })).toContain('60');
  });
});
