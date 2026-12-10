import { ChangeDetectionStrategy, Component, input, model, output, signal } from '@angular/core';
import { ButtonModule } from 'primeng/button';
import { DialogModule } from 'primeng/dialog';

import { KINDS, kindText } from '../../features/my-requests/requests';

export type RequestMode = 'fixed' | 'time' | 'add';

export interface RequestDraft {
  reason: string;
  time?: string;
  kind?: string;
}

@Component({
  selector: 'cw-request-dialog',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, DialogModule],
  template: `
    <p-dialog [header]="title()" [modal]="true" [(visible)]="visible" [style]="{ width: '28rem' }">
      <form class="form" (submit)="send($event)">
        @if (description()) {
          <p data-test="description">{{ description() }}</p>
        }
        @if (mode() === 'add') {
          <label
            ><span i18n="@@request.kind">Punch</span>
            <select name="kind" [value]="kind()" (change)="kind.set($any($event.target).value)">
              @for (k of kinds; track k) {
                <option [value]="k">{{ kindText(k) }}</option>
              }
            </select>
          </label>
        }
        @if (mode() !== 'fixed') {
          <label
            ><span i18n="@@request.time">Time</span>
            <input type="time" name="time" required [value]="time()" (input)="time.set($any($event.target).value)" />
          </label>
        }
        <label
          ><span i18n="@@request.reason">Reason</span>
          <textarea
            name="reason"
            rows="3"
            required
            maxlength="1000"
            [value]="reason()"
            (input)="reason.set($any($event.target).value)"
          ></textarea>
        </label>
        <p-button type="submit" label="Submit request" [disabled]="!ready()" i18n-label="@@request.submit" />
      </form>
    </p-dialog>
  `,
  styles: `
    .form {
      display: grid;
      gap: 0.75rem;
    }
    label {
      display: grid;
      gap: 0.25rem;
    }
  `,
})
export class RequestDialog {
  readonly visible = model(false);
  readonly title = input.required<string>();
  readonly description = input('');
  readonly mode = input<RequestMode>('fixed');
  readonly submitted = output<RequestDraft>();

  protected readonly kinds = KINDS;
  protected readonly kindText = kindText;
  protected readonly reason = signal('');
  protected readonly time = signal('');
  protected readonly kind = signal('in');

  protected ready(): boolean {
    return this.reason().trim().length > 0 && (this.mode() === 'fixed' || /^\d{2}:\d{2}$/.test(this.time()));
  }

  protected send(event: Event): void {
    event.preventDefault();
    if (!this.ready()) {
      return;
    }
    this.submitted.emit({
      reason: this.reason().trim(),
      time: this.mode() === 'fixed' ? undefined : this.time(),
      kind: this.mode() === 'add' ? this.kind() : undefined,
    });
    this.reason.set('');
    this.time.set('');
    this.visible.set(false);
  }
}
