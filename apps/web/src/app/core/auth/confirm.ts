import { DatePipe } from '@angular/common';
import { ChangeDetectionStrategy, Component, inject, signal } from '@angular/core';
import { ActivatedRoute, Router } from '@angular/router';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { ProgressSpinnerModule } from 'primeng/progressspinner';

import { ActivationCode, PairingCode } from '../../../api/organization';
import { operationText } from '../../shared/access-text';
import { ApiProblem } from '../problems';
import { Confirmation, PendingConfirmation } from './confirmation';

type Phase = 'ask' | 'working' | 'done' | 'waiting' | 'failed' | 'none';

@Component({
  selector: 'cw-confirm',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, DatePipe, MessageModule, ProgressSpinnerModule],
  template: `
    <section class="confirm" data-test="confirm">
      @if (pending; as p) {
        <h1>{{ operationText(p.request.operation) }}</h1>
      }
      @switch (phase()) {
        @case ('ask') {
          <p i18n="@@confirm.ask">
            This operation needs your password and second factor again. You have 5 minutes to confirm it.
          </p>
          <div class="actions">
            <p-button label="Confirm" data-test="confirm-login" (onClick)="login()" i18n-label="@@confirm.login" />
            <p-button label="Cancel" [text]="true" (onClick)="back()" i18n-label="@@confirm.cancel" />
          </div>
        }
        @case ('working') {
          <p-progress-spinner ariaLabel="Confirming" i18n-ariaLabel="@@confirm.working" />
        }
        @case ('waiting') {
          <p-message severity="info" data-test="confirm-waiting" i18n="@@confirm.waiting"
            >Confirmed. A second administrator has 24 hours to approve it.</p-message
          >
        }
        @case ('done') {
          <p-message severity="success" data-test="confirm-done" i18n="@@confirm.done">Done.</p-message>
        }
        @case ('failed') {
          <p-message severity="error" data-test="confirm-failed">{{ error() }}</p-message>
        }
        @case ('none') {
          <p i18n="@@confirm.none">There is nothing to confirm.</p>
        }
      }
      @if (code(); as c) {
        <img [src]="'data:image/png;base64,' + c.qr" alt="" data-test="confirm-qr" />
        <code data-test="confirm-code">{{ c.code }}</code>
        <p>
          <span i18n="@@confirm.validUntil">Valid until</span> {{ c.expiresAt | date: 'dd.MM.yyyy HH:mm' }}.
          <span i18n="@@confirm.once">The code is shown only once.</span>
        </p>
      }
      @if (phase() !== 'ask' && phase() !== 'working') {
        <p-button label="Back" data-test="confirm-back" (onClick)="back()" i18n-label="@@confirm.back" />
      }
    </section>
  `,
  styles: `
    .confirm {
      display: grid;
      justify-items: start;
      gap: 1rem;
      padding: 1rem;
    }
    .actions {
      display: flex;
      gap: 0.75rem;
    }
    img {
      width: 16rem;
    }
  `,
})
export class Confirm {
  private readonly confirmation = inject(Confirmation);
  private readonly router = inject(Router);
  protected readonly pending = this.confirmation.pending();
  protected readonly phase = signal<Phase>(this.pending ? 'ask' : 'none');
  protected readonly error = signal('');
  protected readonly code = signal<ActivationCode | PairingCode | null>(null);
  protected readonly operationText = operationText;

  constructor() {
    const query = inject(ActivatedRoute).snapshot.queryParamMap;
    const [code, state] = [query.get('code'), query.get('state')];
    if (code || query.get('error')) {
      this.confirmation.clear();
      history.replaceState(history.state, '', '/confirm');
      if (this.pending && code && state === this.pending.state) {
        void this.finish(this.pending, code);
      } else if (this.pending) {
        this.fail($localize`:@@confirm.interrupted:The sign-in was not completed. Start the operation again.`);
      }
    }
  }

  protected async login(): Promise<void> {
    if (this.pending) {
      this.phase.set('working');
      location.assign(await this.confirmation.loginUrl(this.pending));
    }
  }

  protected back(): void {
    this.confirmation.clear();
    void this.router.navigateByUrl(this.pending?.returnTo ?? '/');
  }

  private async finish(pending: PendingConfirmation, code: string): Promise<void> {
    this.phase.set('working');
    try {
      const response = await this.confirmation.finish(pending, code);
      const body = response.body as ActivationCode | PairingCode | null;
      if (body && 'qr' in body && 'code' in body) {
        this.code.set(body);
      }
      this.phase.set(response.status === 202 ? 'waiting' : 'done');
    } catch (e) {
      this.fail(e instanceof ApiProblem ? e.message : String(e));
    }
  }

  private fail(message: string): void {
    this.error.set(message);
    this.phase.set('failed');
  }
}
