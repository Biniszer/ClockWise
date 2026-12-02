import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';

import { Segment } from '../../../api/worktime';

interface Bar {
  key: string;
  left: number;
  width: number;
  certain: boolean;
  inProgress: boolean;
  gaps: { left: number; width: number; kind: string }[];
}

@Component({
  selector: 'cw-day-timeline',
  changeDetection: ChangeDetectionStrategy.OnPush,
  template: `
    <div class="axis" role="img" [attr.aria-label]="label()">
      @for (bar of bars(); track bar.key) {
        <div
          class="segment"
          [class.uncertain]="!bar.certain"
          [class.live]="bar.inProgress"
          [style.left.%]="bar.left"
          [style.width.%]="bar.width"
        ></div>
        @for (gap of bar.gaps; track $index) {
          <div class="gap" [class]="gap.kind" [style.left.%]="gap.left" [style.width.%]="gap.width"></div>
        }
      }
    </div>
    <div class="hours">
      @for (hour of hours; track hour) {
        <span>{{ hour }}</span>
      }
    </div>
  `,
  styles: `
    .axis {
      position: relative;
      height: 2.5rem;
      border-radius: 0.5rem;
      background: var(--cw-track);
      overflow: hidden;
    }
    .segment,
    .gap {
      position: absolute;
      top: 0;
      bottom: 0;
    }
    .segment {
      background: var(--cw-working);
    }
    .segment.uncertain {
      background: repeating-linear-gradient(45deg, var(--cw-working) 0 6px, transparent 6px 12px);
    }
    .segment.live {
      opacity: 0.75;
    }
    .gap {
      top: 25%;
      bottom: 25%;
      background: var(--cw-off);
    }
    .gap.break {
      background: var(--cw-break);
    }
    .hours {
      display: flex;
      justify-content: space-between;
      font-size: 0.75rem;
      opacity: 0.7;
    }
  `,
})
export class DayTimeline {
  readonly day = input.required<string>();
  readonly segments = input.required<readonly Segment[]>();
  readonly label = input('');
  protected readonly hours = ['0', '6', '12', '18', '24'];

  protected readonly bars = computed<Bar[]>(() => {
    const [year, month, date] = this.day().split('-').map(Number);
    const start = new Date(year, month - 1, date).getTime();
    const end = new Date(year, month - 1, date + 1).getTime();
    const place = (from: string, to: string) => {
      const a = Math.max(start, Date.parse(from));
      const b = Math.min(end, Date.parse(to));
      return { left: ((a - start) / (end - start)) * 100, width: (Math.max(0, b - a) / (end - start)) * 100 };
    };
    return this.segments().map((s) => ({
      key: s.key,
      certain: s.certain,
      inProgress: s.inProgress,
      ...place(s.start, s.end),
      gaps: s.interruptions.map((i) => ({ ...place(i.start, i.end), kind: i.kind })),
    }));
  });
}
