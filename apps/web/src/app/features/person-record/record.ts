import { DatePipe } from '@angular/common';
import { ChangeDetectionStrategy, Component, computed, effect, inject, signal } from '@angular/core';
import { rxResource, toSignal } from '@angular/core/rxjs-interop';
import { ActivatedRoute, RouterLink } from '@angular/router';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { Observable, firstValueFrom, map, of } from 'rxjs';

import { DefaultService as OrganizationApi } from '../../../api/organization';
import {
  Calculation,
  Correction,
  CorrectionRequest,
  DayResult,
  DecisionKind,
  Issue,
  Op,
  OriginalEvent,
  Segment,
  DefaultService as WorktimeApi,
} from '../../../api/worktime';
import { ChangesService } from '../../core/changes';
import { Can } from '../../core/permissions';
import { issueText } from '../../shared/format';
import { DayTimeline } from '../../shared/ui/day-timeline';
import { Choice, RequestDialog, RequestDraft, RequestMode } from '../../shared/ui/request-dialog';
import { addDays } from '../my-period/period';
import { atOn, describe, kindText, opForIssue } from '../my-requests/requests';

export function weekOf(day: string): string[] {
  const shift = (new Date(`${day}T00:00:00Z`).getUTCDay() + 6) % 7;
  const monday = addDays(day, -shift);
  return Array.from({ length: 7 }, (_, i) => addDays(monday, i));
}

export function localDay(at: string, zone: string): string {
  return new Date(at).toLocaleDateString('sv-SE', { timeZone: zone });
}

export function overtime(d: DayResult): number {
  return (d.measures['overtime_daily_lower'] ?? 0) + (d.measures['overtime_daily_higher'] ?? 0);
}

export interface DayView {
  day: string;
  segments: Segment[];
  issues: Issue[];
  results: DayResult[];
  punches: OriginalEvent[];
}

export function dayViews(
  days: readonly string[],
  calc: Calculation | undefined,
  punches: readonly OriginalEvent[],
  zone: string,
): DayView[] {
  return days.map((day) => ({
    day,
    segments: calc?.segments.filter((s) => s.workDate === day) ?? [],
    issues: calc?.issues.filter((i) => i.date === day) ?? [],
    results: calc?.days.filter((d) => d.date === day) ?? [],
    punches: punches.filter((e) => localDay(e.at, zone) === day),
  }));
}

@Component({
  selector: 'cw-person-record',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, Can, DatePipe, DayTimeline, MessageModule, RequestDialog, RouterLink],
  template: `
    <section class="record">
      <header>
        <h1>{{ name(personId()) }}</h1>
        <a [routerLink]="['/people', personId(), 'period']" i18n="@@record.period">Period</a>
      </header>
      <div class="controls">
        <p-button
          icon="pi pi-chevron-left"
          [text]="true"
          ariaLabel="Previous"
          (onClick)="move(-1)"
          i18n-ariaLabel="@@record.previous"
        />
        <input type="date" [value]="day()" (change)="day.set($any($event.target).value)" />
        <p-button
          icon="pi pi-chevron-right"
          [text]="true"
          ariaLabel="Next"
          (onClick)="move(1)"
          i18n-ariaLabel="@@record.next"
        />
        <label
          ><input type="checkbox" [checked]="week()" (change)="week.set($any($event.target).checked)" />
          <span i18n="@@record.week">Week</span></label
        >
        <div class="tabs" role="tablist">
          <button
            type="button"
            role="tab"
            [attr.aria-selected]="tab() === 'record'"
            (click)="tab.set('record')"
            i18n="@@record.record"
          >
            Record
          </button>
          <button
            type="button"
            role="tab"
            [attr.aria-selected]="tab() === 'history'"
            (click)="tab.set('history')"
            i18n="@@record.history"
          >
            Correction history
          </button>
        </div>
      </div>
      @if (error()) {
        <p-message severity="error">{{ error() }}</p-message>
      }
      @if (tab() === 'record') {
        @for (v of views(); track v.day) {
          <article class="day" data-test="day">
            <h2>{{ v.day }}</h2>
            <cw-day-timeline [day]="v.day" [segments]="v.segments" [label]="v.day" />
            <ul class="issues">
              @for (issue of v.issues; track $index) {
                <li>
                  {{ issueText(issue.code) }}
                  @if (opFor(issue); as op) {
                    <p-button
                      *cwCan="['attendance_event.correct']"
                      label="Correct"
                      [text]="true"
                      size="small"
                      data-test="correct"
                      (onClick)="direct(op)"
                      i18n-label="@@record.correct"
                    />
                  }
                </li>
              }
              @for (s of unassigned(v.segments); track s.key) {
                <li *cwCan="['attendance_event.correct']">
                  <span i18n="@@record.unassigned">Work period without an employment</span>
                  <p-button
                    label="Assign"
                    [text]="true"
                    size="small"
                    (onClick)="assign(s)"
                    i18n-label="@@record.assign"
                  />
                </li>
              }
              @for (r of v.results; track r.employmentId) {
                @if ((r.measures['off_plan_unapproved'] ?? 0) > 0) {
                  <li *cwCan="['off_plan.approve']">
                    <span i18n="@@record.offPlan">Time outside the plan to approve</span>
                    <p-button
                      label="Approve"
                      [text]="true"
                      size="small"
                      (onClick)="offPlan(r)"
                      i18n-label="@@record.approveOffPlan"
                    />
                  </li>
                }
                @if (overtime(r) > 0) {
                  <li *cwCan="['time_bank.assign']">
                    <span i18n="@@record.overtime">Overtime</span>
                    <p-button
                      label="Bank or payout"
                      [text]="true"
                      size="small"
                      (onClick)="destination(r)"
                      i18n-label="@@record.destination"
                    />
                  </li>
                }
              }
            </ul>
            <ul class="punches" data-test="punches">
              @for (e of v.punches; track e.id) {
                <li [class.cancelled]="e.cancelledBy || e.replacedBy" [attr.title]="trace(e)">
                  {{ e.at | date: 'HH:mm' }} {{ kindText(e.kind) }}
                  @if (!e.cancelledBy && !e.replacedBy) {
                    <ng-container *cwCan="['attendance_event.correct']">
                      <p-button
                        label="Change time"
                        [text]="true"
                        size="small"
                        (onClick)="change(e, v.day)"
                        i18n-label="@@myDay.changeTime"
                      />
                      <p-button
                        label="Remove"
                        [text]="true"
                        size="small"
                        (onClick)="remove(e)"
                        i18n-label="@@myDay.remove"
                      />
                    </ng-container>
                  }
                </li>
              }
            </ul>
            <p-button
              *cwCan="['attendance_event.correct']"
              label="Add a missing punch"
              [text]="true"
              size="small"
              (onClick)="add(v.day)"
              i18n-label="@@myDay.addPunch"
            />
          </article>
        }
        <h2 i18n="@@record.pending">Pending requests</h2>
        @for (r of pending(); track r.id) {
          <div class="request" data-test="pending">
            <span>{{ describe(r.op) }} — {{ r.reason }}</span>
            <ng-container *cwCan="['correction_request.approve']">
              <p-button
                label="Approve"
                [text]="true"
                size="small"
                data-test="approve"
                (onClick)="approve(r)"
                i18n-label="@@record.approve"
              />
              <p-button
                label="Reject"
                [text]="true"
                size="small"
                severity="danger"
                (onClick)="reject(r)"
                i18n-label="@@record.reject"
              />
            </ng-container>
          </div>
        } @empty {
          <p i18n="@@record.noPending">No pending requests.</p>
        }
      } @else {
        <ul class="history" data-test="history">
          @for (c of history(); track c.id) {
            <li>
              <strong>{{ describe(c.op) }}</strong> — {{ c.reason }}
              <small
                >{{ c.createdAt | date: 'dd.MM HH:mm' }}, {{ name(c.authorPersonId) }},
                @if (c.requestId) {
                  <span i18n="@@record.fromRequest">from a request</span>
                } @else {
                  <span i18n="@@record.directly">directly</span>
                }
              </small>
            </li>
          } @empty {
            <li i18n="@@record.noCorrections">No corrections in this period.</li>
          }
        </ul>
      }
      <cw-request-dialog
        [(visible)]="dialog"
        [title]="dialogTitle()"
        [description]="dialogText()"
        [mode]="dialogMode()"
        [choices]="choices()"
        [choiceLabel]="choiceLabel()"
        (submitted)="send($event)"
      />
    </section>
  `,
  styles: `
    .record {
      display: grid;
      gap: 0.75rem;
      padding: 1rem;
    }
    header,
    .controls,
    .tabs {
      display: flex;
      gap: 1rem;
      align-items: center;
    }
    .tabs [aria-selected='true'] {
      font-weight: 600;
      text-decoration: underline;
    }
    .day h2 {
      font-size: 1rem;
      margin: 0.5rem 0;
    }
    .cancelled {
      text-decoration: line-through;
      opacity: 0.6;
    }
    ul {
      margin: 0.25rem 0;
    }
  `,
})
export class PersonRecord {
  private readonly worktime = inject(WorktimeApi);
  private readonly organization = inject(OrganizationApi);
  private readonly changes = inject(ChangesService);
  private readonly params = toSignal(inject(ActivatedRoute).paramMap);
  private readonly zone = Intl.DateTimeFormat().resolvedOptions().timeZone;

  protected readonly issueText = issueText;
  protected readonly kindText = kindText;
  protected readonly overtime = overtime;
  protected readonly personId = computed(() => this.params()?.get('personId') ?? '');
  protected readonly day = signal(new Date().toISOString().slice(0, 10));
  protected readonly week = signal(false);
  protected readonly tab = signal<'record' | 'history'>('record');
  protected readonly error = signal('');
  private readonly version = signal(0);
  protected readonly days = computed(() => (this.week() ? weekOf(this.day()) : [this.day()]));

  private readonly range = computed(() => {
    const id = this.personId();
    const days = this.days();
    return id ? { id, from: days[0], to: days[days.length - 1], v: this.version() } : undefined;
  });
  private readonly calculation = rxResource({
    params: () => this.range(),
    stream: ({ params }) => this.worktime.calculation({ id: params.id, from: params.from, to: params.to }),
  });
  private readonly punches = rxResource({
    params: () => this.range(),
    stream: ({ params }) =>
      this.worktime
        .originalEvents({ id: params.id, from: addDays(params.from, -1), to: addDays(params.to, 1) })
        .pipe(map((r) => r.items)),
  });
  private readonly period = computed(() => {
    const r = this.range();
    const periods = this.calculation.hasValue() ? this.calculation.value().periods : [];
    if (!r) {
      return undefined;
    }
    const from = [r.from, ...periods.map((p) => p.start)].sort()[0];
    const to = [r.to, ...periods.map((p) => p.end)].sort().reverse()[0];
    return { id: r.id, from, to, v: r.v };
  });
  private readonly corrections = rxResource({
    params: () => this.period(),
    stream: ({ params }) =>
      this.worktime
        .listCorrections({ id: params.id, from: params.from, to: params.to, limit: 500 })
        .pipe(map((p) => p.items)),
  });
  private readonly requests = rxResource({
    params: () => this.range(),
    stream: () => this.worktime.listRequests({ limit: 100 }).pipe(map((p) => p.items)),
  });

  protected readonly views = computed(() =>
    dayViews(
      this.days(),
      this.calculation.hasValue() ? this.calculation.value() : undefined,
      this.punches.hasValue() ? this.punches.value() : [],
      this.zone,
    ),
  );
  protected readonly history = computed(() => (this.corrections.hasValue() ? this.corrections.value() : []));
  protected readonly pending = computed(() =>
    (this.requests.hasValue() ? this.requests.value() : []).filter(
      (r) => r.personId === this.personId() && r.state === 'submitted',
    ),
  );
  private readonly employments = computed(() => [
    ...new Set((this.calculation.hasValue() ? this.calculation.value().periods : []).map((p) => p.employmentId)),
  ]);
  private readonly people = computed(() => [
    ...new Set([this.personId(), ...this.history().map((c) => c.authorPersonId)].filter(Boolean)),
  ]);
  private readonly names = rxResource({
    params: () => this.people(),
    stream: ({ params }) =>
      params.length === 0
        ? of(new Map<string, string>())
        : this.organization
            .listPersons({ id: params.slice(0, 500) })
            .pipe(map((p) => new Map(p.items.map((x) => [x.id, `${x.firstName} ${x.lastName}`])))),
  });

  protected readonly dialog = signal(false);
  protected readonly dialogTitle = signal('');
  protected readonly dialogText = signal('');
  protected readonly dialogMode = signal<RequestMode>('fixed');
  protected readonly choices = signal<Choice[]>([]);
  protected readonly choiceLabel = signal('');
  private action: (draft: RequestDraft) => Observable<unknown> = () => of(null);

  constructor() {
    effect((cleanup) => {
      const id = this.personId();
      if (!id) {
        return;
      }
      const sub = this.changes.watch('worktime', [id]).subscribe((e) => {
        if (e.event === 'changed') {
          this.version.update((v) => v + 1);
        }
      });
      cleanup(() => sub.unsubscribe());
    });
  }

  protected name(id: string): string {
    return (this.names.hasValue() ? this.names.value().get(id) : undefined) ?? id.slice(0, 8);
  }

  protected move(step: number): void {
    this.day.set(addDays(this.day(), step * this.days().length));
  }

  protected opFor(issue: Issue): Op | null {
    return opForIssue(issue);
  }

  protected unassigned(segments: readonly Segment[]): Segment[] {
    return this.employments().length > 1 ? segments.filter((s) => !s.employmentId) : [];
  }

  protected trace(e: OriginalEvent): string | null {
    const id = e.cancelledBy ?? e.replacedBy;
    const c = id ? this.history().find((x) => x.id === id) : undefined;
    return c ? `${this.name(c.authorPersonId)}, ${new Date(c.createdAt).toLocaleString('pl-PL')}: ${c.reason}` : null;
  }

  private open(
    title: string,
    mode: RequestMode,
    action: (draft: RequestDraft) => Observable<unknown>,
    text = '',
    choices: Choice[] = [],
    choiceLabel = '',
  ): void {
    this.error.set('');
    this.dialogTitle.set(title);
    this.dialogMode.set(mode);
    this.dialogText.set(text);
    this.choices.set(choices);
    this.choiceLabel.set(choiceLabel);
    this.action = action;
    this.dialog.set(true);
  }

  private correct(build: (draft: RequestDraft) => Op): (draft: RequestDraft) => Observable<Correction> {
    return (draft) =>
      this.worktime.createCorrection({
        id: this.personId(),
        newCorrection: { id: crypto.randomUUID(), op: build(draft), reason: draft.reason },
      });
  }

  protected direct(op: Op): void {
    this.open(
      $localize`:@@record.correctTitle:Correction`,
      'fixed',
      this.correct(() => op),
      describe(op, this.zone),
    );
  }

  protected change(e: OriginalEvent, day: string): void {
    this.open(
      $localize`:@@myDay.changeTitle:Change the punch time`,
      'time',
      this.correct(
        (d) =>
          ({
            kind: 'replace_attendance_event',
            cancel: e.id,
            add: { kind: e.kind, at: atOn(day, d.time ?? '00:00', this.zone), remote: e.remote },
          }) as Op,
      ),
    );
  }

  protected remove(e: OriginalEvent): void {
    this.open(
      $localize`:@@myDay.removeTitle:Remove the punch`,
      'fixed',
      this.correct(() => ({ kind: 'cancel_attendance_event', attendanceEvent: e.id }) as Op),
    );
  }

  protected add(day: string): void {
    this.open(
      $localize`:@@myDay.addTitle:Add a missing punch`,
      'add',
      this.correct(
        (d) =>
          ({
            kind: 'add_attendance_event',
            attendanceEvent: { kind: d.kind ?? 'in', at: atOn(day, d.time ?? '00:00', this.zone), remote: false },
          }) as Op,
      ),
    );
  }

  protected assign(s: Segment): void {
    this.open(
      $localize`:@@record.assignTitle:Assign the work period`,
      'fixed',
      this.correct((d) => ({ kind: 'assign_segment', segment: s.key, employmentId: d.choice ?? '' }) as Op),
      '',
      this.employments().map((e, i) => ({ value: e, label: $localize`:@@record.employmentN:Employment ${i + 1}:n:` })),
      $localize`:@@record.employment:Employment`,
    );
  }

  protected offPlan(r: DayResult): void {
    this.open(
      $localize`:@@record.offPlanTitle:Approve time outside the plan`,
      'span',
      this.correct(
        (d) =>
          ({
            kind: 'approve_off_plan',
            employmentId: r.employmentId,
            start: atOn(r.date, d.time ?? '00:00', this.zone),
            end: atOn(r.date, d.until ?? '00:00', this.zone),
            category: d.choice ?? 'overtime',
          }) as Op,
      ),
      '',
      [
        { value: 'overtime', label: $localize`:@@record.categoryOvertime:Overtime` },
        { value: 'make_up', label: $localize`:@@record.categoryMakeUp:Making up time` },
      ],
      $localize`:@@record.category:Category`,
    );
  }

  protected destination(r: DayResult): void {
    this.open(
      $localize`:@@record.destinationTitle:Overtime: bank or payout`,
      'fixed',
      this.correct(
        (d) =>
          ({
            kind: 'set_overtime_destination',
            employmentId: r.employmentId,
            date: r.date,
            destination: d.choice ?? 'bank',
          }) as Op,
      ),
      '',
      [
        { value: 'bank', label: $localize`:@@record.toBank:Time bank` },
        { value: 'payout', label: $localize`:@@record.toPayout:Payout` },
      ],
      $localize`:@@record.destinationLabel:Destination`,
    );
  }

  protected async approve(r: CorrectionRequest): Promise<void> {
    await this.run(
      this.worktime.decide({ id: r.id, ifMatch: `"${r.version}"`, decision: { decision: DecisionKind.Approve } }),
    );
  }

  protected reject(r: CorrectionRequest): void {
    this.open(
      $localize`:@@record.rejectTitle:Reject the request`,
      'fixed',
      (d) =>
        this.worktime.decide({
          id: r.id,
          ifMatch: `"${r.version}"`,
          decision: { decision: DecisionKind.Reject, reason: d.reason },
        }),
      describe(r.op, this.zone),
    );
  }

  protected async send(draft: RequestDraft): Promise<void> {
    await this.run(this.action(draft));
  }

  private async run(call: Observable<unknown>): Promise<void> {
    try {
      await firstValueFrom(call);
      this.version.update((v) => v + 1);
    } catch (e) {
      this.error.set(e instanceof Error ? e.message : String(e));
    }
  }

  protected describe(op: Op): string {
    return describe(op, this.zone);
  }
}
