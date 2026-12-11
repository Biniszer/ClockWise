import { DatePipe } from '@angular/common';
import { ChangeDetectionStrategy, Component, OnDestroy, computed, effect, inject, signal } from '@angular/core';
import { rxResource, toSignal } from '@angular/core/rxjs-interop';
import { ActivatedRoute } from '@angular/router';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { firstValueFrom, interval, map } from 'rxjs';

import { DefaultService as WorktimeApi, Issue, Op, OriginalEvent } from '../../../api/worktime';

import { SessionStore } from '../../core/session.store';
import { hoursAndMinutes, issueText } from '../../shared/format';
import { DayTimeline } from '../../shared/ui/day-timeline';
import { RequestDialog, RequestDraft, RequestMode } from '../../shared/ui/request-dialog';
import { uuidv7 } from '../../shared/uuid';
import { atOn, describe, kindText, opForIssue } from '../my-requests/requests';
import { CLOCK, elapsed, isoDay, shiftDay } from './day';
import { MyDayStore } from './my-day.store';

@Component({
  selector: 'cw-my-day',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, MessageModule, DayTimeline, RequestDialog, DatePipe],
  template: `
    <section class="day">
      <header>
        <h1 i18n="@@myDay.title">My day</h1>
        <nav class="switch">
          <p-button
            label="‹"
            [text]="true"
            (onClick)="move(-1)"
            ariaLabel="Previous day"
            i18n-ariaLabel="@@myDay.previous"
          />
          <input
            type="date"
            [value]="store.day()"
            (change)="pick($event)"
            aria-label="Day"
            i18n-aria-label="@@myDay.pick"
          />
          <p-button label="›" [text]="true" (onClick)="move(1)" ariaLabel="Next day" i18n-ariaLabel="@@myDay.next" />
          @if (!store.isToday()) {
            <p-button label="Today" [text]="true" (onClick)="today()" i18n-label="@@myDay.today" />
          }
        </nav>
      </header>

      @if (store.isToday()) {
        <p class="status" data-test="status">{{ status() }}</p>
      }

      @if (store.error()) {
        <p-message severity="error">{{ store.error() }}</p-message>
      } @else if (store.noPolicy()) {
        <p-message severity="warn" data-test="no-policy" i18n="@@myDay.noPolicy"
          >No working time policy is assigned. HR needs to assign one before measures can be calculated.</p-message
        >
      } @else if (store.noEmployment()) {
        <p-message severity="info" data-test="no-employment" i18n="@@myDay.noEmployment"
          >No employment on this day.</p-message
        >
      }

      <cw-day-timeline
        [day]="store.day()"
        [segments]="store.segments()"
        label="Day timeline"
        i18n-label="@@myDay.timeline"
      />

      @if (store.measures(); as m) {
        <dl class="measures">
          <dt i18n="@@measure.worked">Worked</dt>
          <dd>{{ duration(m.worked) }}</dd>
          <dt i18n="@@measure.offPlan">Off-plan</dt>
          <dd>{{ duration(m.offPlan) }}</dd>
          <dt i18n="@@measure.overtime">Overtime</dt>
          <dd>{{ duration(m.overtime) }}</dd>
          <dt i18n="@@measure.balance">Balance against the norm</dt>
          <dd>{{ duration(m.balance) }}</dd>
        </dl>
      }

      @if (store.dayIssues().length > 0) {
        <h2 i18n="@@myDay.issues">Issues</h2>
        <ul class="issues">
          @for (issue of store.dayIssues(); track $index) {
            <li>
              {{ issueText(issue.code) }}
              @if (opFor(issue); as op) {
                <p-button
                  label="Request a correction"
                  [text]="true"
                  size="small"
                  data-test="issue-request"
                  (onClick)="ask(op)"
                  i18n-label="@@myDay.requestFix"
                />
              }
            </li>
          }
        </ul>
      }

      <h2 i18n="@@myDay.punches">Punches</h2>
      <ul class="punches" data-test="punches">
        @for (e of punches.hasValue() ? punches.value() : []; track e.id) {
          <li [class.cancelled]="e.cancelledBy || e.replacedBy">
            {{ e.at | date: 'HH:mm' }} {{ kindText(e.kind) }}
            @if (!e.cancelledBy && !e.replacedBy) {
              <p-button
                label="Change time"
                [text]="true"
                size="small"
                (onClick)="change(e)"
                i18n-label="@@myDay.changeTime"
              />
              <p-button label="Remove" [text]="true" size="small" (onClick)="remove(e)" i18n-label="@@myDay.remove" />
            }
          </li>
        }
      </ul>
      <p-button
        label="Add a missing punch"
        [outlined]="true"
        data-test="add-punch"
        (onClick)="add()"
        i18n-label="@@myDay.addPunch"
      />
      @if (filed()) {
        <p-message severity="success" data-test="filed" i18n="@@myDay.filed"
          >Request submitted — see My correction requests.</p-message
        >
      }
      <cw-request-dialog
        [(visible)]="dialog"
        [title]="dialogTitle()"
        [description]="dialogText()"
        [mode]="dialogMode()"
        (submitted)="file($event)"
      />
    </section>
  `,
  styles: `
    .day {
      display: grid;
      gap: 1rem;
      max-width: 48rem;
      margin: 0 auto;
      padding: 1rem;
    }
    header {
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      justify-content: space-between;
      gap: 0.5rem;
    }
    h1 {
      margin: 0;
      font-size: 1.5rem;
    }
    .switch {
      display: flex;
      align-items: center;
      gap: 0.25rem;
    }
    .status {
      margin: 0;
      font-size: 1.25rem;
      font-variant-numeric: tabular-nums;
    }
    .measures {
      display: grid;
      grid-template-columns: 1fr auto;
      gap: 0.25rem 1rem;
      margin: 0;
    }
    dd {
      margin: 0;
      text-align: right;
      font-variant-numeric: tabular-nums;
    }
    .issues {
      margin: 0;
      padding-left: 1.25rem;
    }
  `,
})
export class MyDay implements OnDestroy {
  protected readonly store = inject(MyDayStore);
  private readonly api = inject(WorktimeApi);
  private readonly zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
  protected readonly kindText = kindText;
  protected readonly dialog = signal(false);
  protected readonly dialogTitle = signal('');
  protected readonly dialogText = signal('');
  protected readonly dialogMode = signal<RequestMode>('fixed');
  protected readonly filed = signal(false);
  private build: (draft: RequestDraft) => Op = () => {
    throw new Error('no request');
  };
  protected readonly punches = rxResource({
    params: () => {
      const id = this.store.personId();
      return id ? { id, day: this.store.day(), calculation: this.store.calculation() } : undefined;
    },
    stream: ({ params }) =>
      this.api.originalEvents({ id: params.id, from: params.day, to: params.day }).pipe(map((r) => r.items)),
  });
  private readonly session = inject(SessionStore);
  private readonly clock = inject(CLOCK);
  private readonly now = toSignal(interval(1000).pipe(map(() => this.clock())), { initialValue: this.clock() });

  protected readonly status = computed(() => {
    const p = this.store.presence();
    const time = (at: string) =>
      new Date(at).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit', hour12: false });
    switch (p.kind) {
      case 'working':
        return $localize`:@@status.working:At work since ${time(p.since)}:since: (${elapsed(p.since, this.now())}:elapsed:)`;
      case 'break':
        return $localize`:@@status.break:On a break since ${time(p.since)}:since: (${elapsed(p.since, this.now())}:elapsed:)`;
      default:
        return $localize`:@@status.off:Off work`;
    }
  });

  constructor() {
    effect(() => {
      const person = this.session.person();
      if (person && person.personId !== this.store.personId()) {
        this.store.open(person.personId);
      }
    });
    const day = inject(ActivatedRoute, { optional: true })?.snapshot.queryParamMap.get('day');
    if (day && /^\d{4}-\d{2}-\d{2}$/.test(day)) {
      this.store.setDay(day);
    }
  }

  ngOnDestroy(): void {
    this.store.close();
  }

  protected duration(minutes: number): string {
    return hoursAndMinutes(minutes);
  }

  protected issueText(code: string): string {
    return issueText(code);
  }

  protected opFor(issue: Issue): Op | null {
    return opForIssue(issue);
  }

  private open(title: string, mode: RequestMode, build: (draft: RequestDraft) => Op, text = ''): void {
    this.filed.set(false);
    this.dialogTitle.set(title);
    this.dialogMode.set(mode);
    this.dialogText.set(text);
    this.build = build;
    this.dialog.set(true);
  }

  protected ask(op: Op): void {
    this.open($localize`:@@myDay.requestTitle:Correction request`, 'fixed', () => op, describe(op, this.zone));
  }

  protected change(e: OriginalEvent): void {
    this.open(
      $localize`:@@myDay.changeTitle:Change the punch time`,
      'time',
      (d) =>
        ({
          kind: 'replace_attendance_event',
          cancel: e.id,
          add: { kind: e.kind, at: atOn(this.store.day(), d.time ?? '00:00', this.zone), remote: e.remote },
        }) as Op,
    );
  }

  protected remove(e: OriginalEvent): void {
    this.open(
      $localize`:@@myDay.removeTitle:Remove the punch`,
      'fixed',
      () => ({ kind: 'cancel_attendance_event', attendanceEvent: e.id }) as Op,
    );
  }

  protected add(): void {
    this.open(
      $localize`:@@myDay.addTitle:Add a missing punch`,
      'add',
      (d) =>
        ({
          kind: 'add_attendance_event',
          attendanceEvent: {
            kind: d.kind ?? 'in',
            at: atOn(this.store.day(), d.time ?? '00:00', this.zone),
            remote: false,
          },
        }) as Op,
    );
  }

  protected async file(draft: RequestDraft): Promise<void> {
    await firstValueFrom(
      this.api.createRequest({
        newCorrectionRequest: { id: uuidv7(), op: this.build(draft), reason: draft.reason },
      }),
    );
    this.filed.set(true);
  }

  protected move(days: number): void {
    this.store.setDay(shiftDay(this.store.day(), days));
  }

  protected today(): void {
    this.store.setDay(isoDay(this.clock()));
  }

  protected pick(event: Event): void {
    const value = (event.target as HTMLInputElement).value;
    if (value) {
      this.store.setDay(value);
    }
  }
}
