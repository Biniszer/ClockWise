import { signal } from '@angular/core';
import { TestBed } from '@angular/core/testing';
import { NEVER, of } from 'rxjs';

import { Calculation, DefaultService as WorktimeApi } from '../../../api/worktime';
import { SessionStore } from '../../core/session.store';
import { CLOCK } from './day';
import { MyDay } from './my-day';
import { PERSON_CHANGES } from './person-changes';

const now = new Date(2026, 11, 2, 8, 15, 30);
const at = (h: number, m: number) => new Date(2026, 11, 2, h, m).toISOString();
const day = { date: '2026-12-02', employmentId: 'e1', measures: { worked: 133, day_norm: 480 } };

async function render(calculation: Calculation) {
  TestBed.configureTestingModule({
    providers: [
      {
        provide: WorktimeApi,
        useValue: { calculation: () => of(calculation), originalEvents: () => of({ items: [] }) },
      },
      { provide: PERSON_CHANGES, useValue: { changes: () => NEVER } },
      { provide: CLOCK, useValue: () => now },
      {
        provide: SessionStore,
        useValue: { person: signal({ personId: 'p1', firstName: 'A', lastName: 'B', permissions: [] }) },
      },
    ],
  });
  const fixture = TestBed.createComponent(MyDay);
  await fixture.whenStable();
  const text = (selector: string) =>
    (fixture.nativeElement as HTMLElement).querySelector(selector)?.textContent?.trim();
  return { fixture, text };
}

const segment = (inProgress: boolean, interruptions: Calculation['segments'][number]['interruptions'] = []) => ({
  certain: true,
  start: at(6, 2),
  end: at(8, 15),
  inProgress,
  interruptions,
  key: 's1',
  workDate: '2026-12-02',
  employmentId: 'e1',
});

describe('WB-05 my day', () => {
  it('shows at work since the start of the open segment', async () => {
    const { text } = await render({ days: [day], issues: [], periods: [], segments: [segment(true)] });
    expect(text('[data-test=status]')).toBe('At work since 06:02 (2:13:30)');
  });

  it('shows the break that is going on', async () => {
    const pause = { kind: 'break' as const, start: at(8, 0), end: at(8, 15), inProgress: true, certain: true };
    const { text } = await render({
      days: [day],
      issues: [],
      periods: [],
      segments: [segment(true, [pause as never])],
    });
    expect(text('[data-test=status]')).toBe('On a break since 08:00 (0:15:30)');
  });

  it('shows off work without an open segment', async () => {
    const { text } = await render({ days: [day], issues: [], periods: [], segments: [segment(false)] });
    expect(text('[data-test=status]')).toBe('Off work');
  });

  it('tells HR to assign a policy', async () => {
    const { text } = await render({
      days: [],
      issues: [{ code: 'no_policy', date: '2026-12-02', blocksClosing: true } as never],
      periods: [],
      segments: [],
    });
    expect(text('[data-test=no-policy]')).toContain('No working time policy');
  });

  it('says there is no employment on the day', async () => {
    const { text } = await render({ days: [], issues: [], periods: [], segments: [] });
    expect(text('[data-test=no-employment]')).toBe('No employment on this day.');
  });

  it('does not say so for an employed person without events on the day', async () => {
    const period = { employmentId: 'e', start: '1900-01-01', end: '9999-12-31', measures: {}, partial: false };
    const { text } = await render({ days: [], issues: [], periods: [period], segments: [] });
    expect(text('[data-test=no-employment]')).toBeFalsy();
  });
});

describe('WB-05 my day requests', () => {
  it('files a request for an issue with a ready correction', async () => {
    const createRequest = vi.fn(() => of({}));
    const calculation: Calculation = {
      segments: [],
      days: [],
      periods: [],
      issues: [
        {
          code: 'missing_out',
          date: new Date().toISOString().slice(0, 10),
          blocksClosing: true,
          suggestion: { key: { anchor: 'a1', missing: 'out' }, at: '', kind: 'out' },
        } as never,
      ],
    };
    TestBed.configureTestingModule({
      providers: [
        { provide: CLOCK, useValue: () => new Date() },
        {
          provide: WorktimeApi,
          useValue: { calculation: () => of(calculation), originalEvents: () => of({ items: [] }), createRequest },
        },
        { provide: PERSON_CHANGES, useValue: { changes: () => NEVER } },
        {
          provide: SessionStore,
          useValue: { person: signal({ personId: 'p1', firstName: 'A', lastName: 'B', permissions: [] }) },
        },
      ],
    });
    const fixture = TestBed.createComponent(MyDay);
    fixture.detectChanges();
    await fixture.whenStable();
    fixture.detectChanges();
    (fixture.nativeElement.querySelector('[data-test=issue-request] button') as HTMLButtonElement).click();
    fixture.detectChanges();
    await fixture.whenStable();
    const dialog = document.querySelector('textarea[name=reason]') as HTMLTextAreaElement;
    dialog.value = 'zapomniałem wyjść';
    dialog.dispatchEvent(new Event('input'));
    fixture.detectChanges();
    (document.querySelector('form') as HTMLFormElement).dispatchEvent(new Event('submit'));
    await fixture.whenStable();
    expect(createRequest).toHaveBeenCalledWith({
      newCorrectionRequest: expect.objectContaining({
        op: { kind: 'accept_suggestion', anchor: 'a1', missing: 'out' },
        reason: 'zapomniałem wyjść',
      }),
    });
  });
});
