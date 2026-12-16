import { ChangeDetectionStrategy, Component, computed, input, output, signal } from '@angular/core';
import { ButtonModule } from 'primeng/button';

import {
  BankAtPeriodEnd,
  OvertimeDestination,
  PolicyVersion,
  UnpaidBreakWithoutAttendanceEvent,
  UnreturnedDayOff,
} from '../../../api/worktime';

export type Flat = Record<string, string | number | boolean>;

export interface Violation {
  field: string;
  minimum?: number | string;
  maximum?: number | string;
  actual: number | string;
}

type Kind = 'minutes' | 'percent' | 'number' | 'bool' | 'time' | 'choice';

interface Field {
  key: string;
  kind: Kind;
  label: () => string;
  choices?: readonly string[];
}

interface Section {
  title: () => string;
  fields: readonly Field[];
}

export const sections: readonly Section[] = [
  {
    title: () => $localize`:@@policy.sectionSystem:Working time system`,
    fields: [
      {
        key: 'system',
        kind: 'choice',
        choices: ['basic', 'equivalent', 'interrupted', 'task'],
        label: () => $localize`:@@policy.system:System`,
      },
      { key: 'equivalentMaxDaily', kind: 'minutes', label: () => $localize`:@@policy.maxDaily:Equivalent: max daily` },
      { key: 'flexibleTime', kind: 'bool', label: () => $localize`:@@policy.flexibleTime:Flexible time` },
      { key: 'managerial', kind: 'bool', label: () => $localize`:@@policy.managerial:Managerial staff` },
      { key: 'closingRequiresHr', kind: 'bool', label: () => $localize`:@@policy.closingRequiresHr:Closing needs HR` },
    ],
  },
  {
    title: () => $localize`:@@policy.sectionPeriod:Settlement period`,
    fields: [
      { key: 'periodMonths', kind: 'number', label: () => $localize`:@@policy.periodMonths:Months` },
      { key: 'periodAnchorMonth', kind: 'number', label: () => $localize`:@@policy.anchorMonth:Starting month` },
    ],
  },
  {
    title: () => $localize`:@@policy.sectionEvents:Attendance events`,
    fields: [
      { key: 'offPlanThreshold', kind: 'minutes', label: () => $localize`:@@policy.offPlan:Off-plan threshold` },
      { key: 'latenessTolerance', kind: 'minutes', label: () => $localize`:@@policy.lateness:Lateness tolerance` },
      {
        key: 'duplicateMergeThreshold',
        kind: 'minutes',
        label: () => $localize`:@@policy.duplicates:Merge duplicates within`,
      },
      { key: 'privateExitCounted', kind: 'bool', label: () => $localize`:@@policy.privateExit:Private exits count` },
    ],
  },
  {
    title: () => $localize`:@@policy.sectionBreaks:Breaks`,
    fields: [
      { key: 'paidBreak', kind: 'minutes', label: () => $localize`:@@policy.paidBreak:Paid break` },
      { key: 'unpaidBreak', kind: 'minutes', label: () => $localize`:@@policy.unpaidBreak:Unpaid break` },
      {
        key: 'unpaidBreakWithoutAttendanceEvent',
        kind: 'choice',
        choices: Object.values(UnpaidBreakWithoutAttendanceEvent),
        label: () => $localize`:@@policy.unpaidWithoutEvent:Unpaid break without an event`,
      },
    ],
  },
  {
    title: () => $localize`:@@policy.sectionOvertime:Overtime`,
    fields: [
      { key: 'overtimeRateLower', kind: 'percent', label: () => $localize`:@@policy.rateLower:Lower supplement` },
      { key: 'overtimeRateHigher', kind: 'percent', label: () => $localize`:@@policy.rateHigher:Higher supplement` },
      {
        key: 'overtimeDefault',
        kind: 'choice',
        choices: Object.values(OvertimeDestination),
        label: () => $localize`:@@policy.overtimeDefault:Overtime by default`,
      },
      {
        key: 'unreturnedDayOff',
        kind: 'choice',
        choices: Object.values(UnreturnedDayOff),
        label: () => $localize`:@@policy.unreturnedDayOff:Day off not given back`,
      },
    ],
  },
  {
    title: () => $localize`:@@policy.sectionBank:Time bank`,
    fields: [
      {
        key: 'bankAtPeriodEnd',
        kind: 'choice',
        choices: Object.values(BankAtPeriodEnd),
        label: () => $localize`:@@policy.bankAtEnd:Bank at period end`,
      },
    ],
  },
  {
    title: () => $localize`:@@policy.sectionNight:Night and Sunday time`,
    fields: [
      { key: 'nightStart', kind: 'time', label: () => $localize`:@@policy.nightStart:Night time starts` },
      { key: 'sundayHolidayStart', kind: 'time', label: () => $localize`:@@policy.sundayStart:Sunday starts` },
    ],
  },
];

const choiceTexts: Record<string, () => string> = {
  basic: () => $localize`:@@policy.basic:basic`,
  equivalent: () => $localize`:@@policy.equivalent:equivalent`,
  interrupted: () => $localize`:@@policy.interrupted:interrupted`,
  task: () => $localize`:@@policy.task:task-based`,
  deduct_per_plan: () => $localize`:@@policy.deductPerPlan:deduct as planned`,
  not_deducted: () => $localize`:@@policy.notDeducted:not deducted`,
  bank: () => $localize`:@@policy.toBank:to the time bank`,
  payout: () => $localize`:@@policy.payout:paid out`,
  carry_over: () => $localize`:@@policy.carryOver:carried over`,
  higher_supplement: () => $localize`:@@policy.higherSupplement:higher supplement`,
};

export function choiceText(value: string): string {
  return choiceTexts[value]?.() ?? value;
}

const units: Partial<Record<Kind, () => string>> = {
  minutes: () => $localize`:@@policy.min:min`,
  percent: () => '%',
};

export const defaultVersion: PolicyVersion = {
  system: 'basic',
  period: { months: 1, anchorMonth: 1 },
  flexibleTime: false,
  offPlanThreshold: 0,
  latenessTolerance: 0,
  duplicateMergeThreshold: 1,
  privateExitCounted: false,
  paidBreak: 15,
  unpaidBreak: 0,
  unpaidBreakWithoutAttendanceEvent: UnpaidBreakWithoutAttendanceEvent.NotDeducted,
  overtimeRateLower: 50,
  overtimeRateHigher: 100,
  overtimeDefault: OvertimeDestination.Payout,
  bankAtPeriodEnd: BankAtPeriodEnd.Payout,
  nightStart: '22:00:00',
  sundayHolidayStart: '06:00:00',
  unreturnedDayOff: UnreturnedDayOff.HigherSupplement,
  managerial: false,
};

export function flatten(v: PolicyVersion): Flat {
  const { system, period, ...rest } = v;
  const equivalent = typeof system === 'object' ? (system as { equivalent: { maxDaily: number } }).equivalent : null;
  return {
    ...rest,
    closingRequiresHr: v.closingRequiresHr ?? false,
    system: equivalent ? 'equivalent' : String(system),
    equivalentMaxDaily: equivalent?.maxDaily ?? 0,
    periodMonths: period.months,
    periodAnchorMonth: period.anchorMonth,
  } as Flat;
}

export function unflatten(f: Flat): PolicyVersion {
  const { system, equivalentMaxDaily, periodMonths, periodAnchorMonth, ...rest } = f;
  return {
    ...(rest as unknown as PolicyVersion),
    system: system === 'equivalent' ? { equivalent: { maxDaily: Number(equivalentMaxDaily) } } : String(system),
    period: { months: Number(periodMonths), anchorMonth: Number(periodAnchorMonth) },
  };
}

export interface DiffRow {
  key: string;
  label: string;
  a: string;
  b: string;
  differs: boolean;
}

export function diff(a: PolicyVersion, b: PolicyVersion): DiffRow[] {
  const fa = flatten(a);
  const fb = flatten(b);
  return sections.flatMap((s) =>
    s.fields.map((f) => ({
      key: f.key,
      label: f.label(),
      a: choiceText(String(fa[f.key])),
      b: choiceText(String(fb[f.key])),
      differs: fa[f.key] !== fb[f.key],
    })),
  );
}

export function violationText(v: Violation): string {
  if (v.minimum !== undefined && v.maximum !== undefined) {
    return $localize`:@@policy.between:Labour Code allows ${v.minimum}:min:–${v.maximum}:max:.`;
  }
  if (v.minimum !== undefined) {
    return $localize`:@@policy.atLeast:Labour Code requires at least ${v.minimum}:min:.`;
  }
  return $localize`:@@policy.atMost:Labour Code allows at most ${v.maximum}:max:.`;
}

@Component({
  selector: 'cw-policy-editor',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule],
  styles: `
    fieldset {
      border: 1px solid var(--cw-track);
      margin: 0.5rem 0;
      display: grid;
      grid-template-columns: repeat(auto-fill, minmax(16rem, 1fr));
      gap: 0.5rem 1rem;
    }
    .field {
      display: grid;
      gap: 0.15rem;
    }
    .error {
      color: var(--p-red-700, #b91c1c);
      font-size: 0.85rem;
    }
  `,
  template: `
    <form (submit)="submit($event)" data-test="policy-editor">
      @for (s of sections; track s.title()) {
        <fieldset>
          <legend>{{ s.title() }}</legend>
          @for (f of s.fields; track f.key) {
            @if (f.key !== 'equivalentMaxDaily' || draft()['system'] === 'equivalent') {
              <div class="field">
                <label [for]="'policy-' + f.key">{{ f.label() }} {{ unit(f) }}</label>
                @switch (f.kind) {
                  @case ('bool') {
                    <input
                      type="checkbox"
                      [id]="'policy-' + f.key"
                      [checked]="draft()[f.key]"
                      (change)="set(f, $any($event.target).checked)"
                    />
                  }
                  @case ('choice') {
                    <select
                      [id]="'policy-' + f.key"
                      [value]="draft()[f.key]"
                      (change)="set(f, $any($event.target).value)"
                    >
                      @for (c of f.choices; track c) {
                        <option [value]="c">{{ choiceText(c) }}</option>
                      }
                    </select>
                  }
                  @case ('time') {
                    <input
                      type="time"
                      [id]="'policy-' + f.key"
                      step="60"
                      [value]="draft()[f.key]"
                      (change)="set(f, $any($event.target).value + ':00')"
                    />
                  }
                  @default {
                    <input
                      type="number"
                      [id]="'policy-' + f.key"
                      min="0"
                      [max]="f.kind === 'number' ? 12 : null"
                      [value]="draft()[f.key]"
                      (change)="set(f, $any($event.target).valueAsNumber)"
                      [attr.data-test]="'field-' + f.key"
                    />
                  }
                }
                @if (errors().get(f.key); as e) {
                  <span class="error" [attr.data-test]="'error-' + f.key">{{ e }}</span>
                }
              </div>
            }
          }
        </fieldset>
      }
      <label>
        <span i18n="@@policy.validFrom">Valid from</span>
        <input type="date" name="validFrom" required [min]="minDate()" [value]="today" data-test="valid-from" />
      </label>
      <p-button type="submit" [label]="submitLabel()" [disabled]="busy()" data-test="save-version" />
    </form>
  `,
})
export class PolicyEditor {
  readonly sections = sections;
  readonly choiceText = choiceText;
  readonly today = new Date().toISOString().slice(0, 10);
  readonly start = input.required<PolicyVersion>();
  readonly violations = input<readonly Violation[]>([]);
  readonly minDate = input<string | null>(null);
  readonly busy = input(false);
  readonly submitLabel = input($localize`:@@policy.saveVersion:Save version`);
  readonly saved = output<{ content: PolicyVersion; validFrom: string }>();
  private readonly edits = signal<Flat>({});
  readonly draft = computed<Flat>(() => ({ ...flatten(this.start()), ...this.edits() }));
  readonly errors = computed(() => new Map(this.violations().map((v) => [v.field, violationText(v)])));

  unit(f: Field): string {
    return units[f.kind]?.() ?? '';
  }

  set(f: Field, value: string | number | boolean): void {
    this.edits.set({ ...this.edits(), [f.key]: value });
  }

  reset(): void {
    this.edits.set({});
  }

  submit(event: Event): void {
    event.preventDefault();
    const validFrom = String(new FormData(event.target as HTMLFormElement).get('validFrom'));
    this.saved.emit({ content: unflatten(this.draft()), validFrom });
  }
}
