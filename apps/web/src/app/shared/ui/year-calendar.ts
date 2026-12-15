import { ChangeDetectionStrategy, Component, computed, input, output } from '@angular/core';

export interface DayMark {
  label: string;
  kind: string;
}

export function iso(year: number, month: number, day: number): string {
  return `${year}-${String(month).padStart(2, '0')}-${String(day).padStart(2, '0')}`;
}

export function monthWeeks(year: number, month: number): (string | null)[][] {
  const first = new Date(Date.UTC(year, month - 1, 1));
  const days = new Date(Date.UTC(year, month, 0)).getUTCDate();
  const offset = (first.getUTCDay() + 6) % 7;
  const cells: (string | null)[] = [...Array<null>(offset).fill(null)];
  for (let d = 1; d <= days; d++) {
    cells.push(iso(year, month, d));
  }
  while (cells.length % 7 !== 0) {
    cells.push(null);
  }
  const weeks: (string | null)[][] = [];
  for (let i = 0; i < cells.length; i += 7) {
    weeks.push(cells.slice(i, i + 7));
  }
  return weeks;
}

export function weekday(date: string): number {
  return (new Date(`${date}T00:00:00Z`).getUTCDay() + 6) % 7;
}

const monthNames = () => [
  $localize`:@@month.1:January`,
  $localize`:@@month.2:February`,
  $localize`:@@month.3:March`,
  $localize`:@@month.4:April`,
  $localize`:@@month.5:May`,
  $localize`:@@month.6:June`,
  $localize`:@@month.7:July`,
  $localize`:@@month.8:August`,
  $localize`:@@month.9:September`,
  $localize`:@@month.10:October`,
  $localize`:@@month.11:November`,
  $localize`:@@month.12:December`,
];

const dayNames = () => [
  $localize`:@@weekday.short.1:Mo`,
  $localize`:@@weekday.short.2:Tu`,
  $localize`:@@weekday.short.3:We`,
  $localize`:@@weekday.short.4:Th`,
  $localize`:@@weekday.short.5:Fr`,
  $localize`:@@weekday.short.6:Sa`,
  $localize`:@@weekday.short.7:Su`,
];

@Component({
  selector: 'cw-year-calendar',
  changeDetection: ChangeDetectionStrategy.OnPush,
  styles: `
    .year {
      display: grid;
      grid-template-columns: repeat(auto-fill, minmax(14rem, 1fr));
      gap: 1rem;
    }
    caption {
      font-weight: 600;
      text-align: left;
    }
    td {
      width: 2rem;
      height: 1.75rem;
      text-align: center;
      cursor: pointer;
      border-radius: 0.25rem;
    }
    td.empty {
      cursor: default;
    }
    td.weekend {
      color: var(--p-surface-500, #64748b);
    }
    td.mark {
      background: var(--p-red-100, #fee2e2);
      color: var(--p-red-800, #991b1b);
      font-weight: 600;
    }
    td.manual {
      background: var(--p-amber-100, #fef3c7);
    }
    td.changed {
      outline: 2px dashed var(--p-primary-color, #2563eb);
    }
    td.removed {
      background: none;
      text-decoration: line-through;
    }
    td.selected {
      outline: 2px solid var(--p-primary-color, #2563eb);
    }
  `,
  template: `
    <div class="year" data-test="year">
      @for (m of months(); track m.month) {
        <table class="month">
          <caption>
            {{
              m.name
            }}
          </caption>
          <thead>
            <tr>
              @for (d of days; track d) {
                <th>{{ d }}</th>
              }
            </tr>
          </thead>
          <tbody>
            @for (w of m.weeks; track $index) {
              <tr>
                @for (d of w; track $index) {
                  <td
                    [class]="classOf(d)"
                    [attr.title]="d ? (marks().get(d)?.label ?? '') : null"
                    [attr.data-date]="d"
                    (click)="d && picked.emit(d)"
                  >
                    {{ d ? +d.slice(8) : '' }}
                  </td>
                }
              </tr>
            }
          </tbody>
        </table>
      }
    </div>
  `,
})
export class YearCalendar {
  readonly year = input.required<number>();
  readonly marks = input<ReadonlyMap<string, DayMark>>(new Map());
  readonly selected = input<string | null>(null);
  readonly picked = output<string>();
  readonly days = dayNames();
  readonly months = computed(() =>
    monthNames().map((name, i) => ({ month: i + 1, name, weeks: monthWeeks(this.year(), i + 1) })),
  );

  classOf(date: string | null): string {
    if (!date) {
      return 'empty';
    }
    const mark = this.marks().get(date);
    return [
      weekday(date) >= 5 ? 'weekend' : '',
      mark ? `mark ${mark.kind}` : '',
      date === this.selected() ? 'selected' : '',
    ]
      .filter(Boolean)
      .join(' ');
  }
}
