import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';

export type MarkStatus = 'working' | 'break' | 'off';

const hands: Record<MarkStatus, { x: number; y: number }> = {
  working: { x: 28, y: 32 },
  break: { x: 18, y: 38.5 },
  off: { x: 11.5, y: 32 },
};

@Component({
  selector: 'cw-mark',
  changeDetection: ChangeDetectionStrategy.OnPush,
  host: { '[class]': 'status()' },
  template: `
    <svg viewBox="3 3.5 57 57" role="img" [attr.aria-label]="label()">
      <g fill="none" stroke-linecap="round" stroke-linejoin="round">
        <path class="ink" stroke-width="4.25" d="M25.78 39.78A11 11 0 1 1 25.78 24.22" />
        <polyline class="ink" stroke-width="4.25" points="33,23 38,41 44.5,29 51,41 56,23" />
        <line class="hand" stroke-width="2.975" x1="18" y1="32" [attr.x2]="hand().x" [attr.y2]="hand().y" />
        <circle class="pivot" stroke="none" cx="18" cy="32" r="2.21" />
      </g>
    </svg>
  `,
  styles: `
    :host {
      display: inline-block;
      width: 2rem;
      height: 2rem;
      --accent: var(--cw-working);
    }
    :host(.break) {
      --accent: var(--cw-break);
    }
    :host(.off) {
      --accent: var(--cw-off);
    }
    svg {
      width: 100%;
      height: 100%;
    }
    .ink {
      stroke: var(--cw-ink);
    }
    .hand {
      stroke: var(--accent);
    }
    .pivot {
      fill: var(--accent);
    }
  `,
})
export class Mark {
  readonly status = input<MarkStatus>('working');
  readonly label = input('ClockWise');
  protected readonly hand = computed(() => hands[this.status()]);
}
