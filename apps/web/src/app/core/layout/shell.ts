import { ChangeDetectionStrategy, Component, computed, inject } from '@angular/core';
import { RouterOutlet } from '@angular/router';
import { OidcSecurityService } from 'angular-auth-oidc-client';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';

import { MyDayStore } from '../../features/my-day/my-day.store';
import { Mark, MarkStatus } from '../../shared/ui/mark';
import { UnexpectedErrors } from '../errors';
import { SessionStore } from '../session.store';

@Component({
  selector: 'cw-shell',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterOutlet, ButtonModule, MessageModule, Mark],
  template: `
    @if (session.auth() === 'in') {
      <header class="bar">
        <cw-mark [status]="status()" />
        <span class="name">clockwise</span>
        <span class="person">{{ person() }}</span>
        <p-button label="Sign out" [text]="true" (onClick)="signOut()" i18n-label="@@shell.signOut" />
      </header>
    }
    @if (errors.last(); as message) {
      <p-message severity="error" [closable]="true">{{ message }}</p-message>
    }
    @switch (session.status()) {
      @case ('unlinked') {
        <main class="notice" data-test="unlinked">
          <p-message severity="warn" i18n="@@shell.unlinked"
            >Your account is not linked to a person in ClockWise. Contact HR.</p-message
          >
        </main>
      }
      @case ('error') {
        <main class="notice">
          <p-message severity="error">{{ session.error() }}</p-message>
          <p-button label="Try again" (onClick)="session.load()" i18n-label="@@shell.retry" />
        </main>
      }
      @default {
        <router-outlet />
      }
    }
  `,
  styles: `
    .bar {
      display: flex;
      align-items: center;
      gap: 0.75rem;
      padding: 0.5rem 1rem;
      border-bottom: 1px solid var(--cw-track);
    }
    .name {
      font-weight: 500;
    }
    .person {
      margin-left: auto;
    }
    .notice {
      display: grid;
      justify-items: center;
      gap: 1rem;
      padding: 4rem 1rem;
    }
  `,
})
export class Shell {
  protected readonly session = inject(SessionStore);
  protected readonly errors = inject(UnexpectedErrors);
  private readonly day = inject(MyDayStore);
  private readonly oidc = inject(OidcSecurityService);

  protected readonly status = computed<MarkStatus>(() => this.day.presence().kind);
  protected readonly person = computed(() => {
    const p = this.session.person();
    return p ? `${p.firstName} ${p.lastName}` : '';
  });

  protected signOut(): void {
    this.oidc.logoff().subscribe();
  }
}
