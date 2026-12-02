import { ChangeDetectionStrategy, Component, inject } from '@angular/core';
import { OidcSecurityService } from 'angular-auth-oidc-client';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';

import { Mark } from '../../shared/ui/mark';
import { SessionStore } from '../session.store';

@Component({
  selector: 'cw-login',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, MessageModule, Mark],
  template: `
    <main class="login">
      <cw-mark class="logo" />
      <h1>clockwise</h1>
      @if (session.auth() === 'unavailable') {
        <p-message severity="error" data-test="unavailable" i18n="@@login.unavailable"
          >The sign-in service is not available.</p-message
        >
        <p-button label="Try again" (onClick)="retry()" i18n-label="@@login.retry" />
      } @else {
        <p-button
          label="Sign in"
          (onClick)="signIn()"
          [disabled]="session.auth() === 'checking'"
          i18n-label="@@login.signIn"
        />
      }
    </main>
  `,
  styles: `
    .login {
      display: grid;
      justify-items: center;
      gap: 1rem;
      padding: 4rem 1rem;
    }
    .logo {
      width: 4rem;
      height: 4rem;
    }
    h1 {
      margin: 0;
      font-weight: 500;
    }
  `,
})
export class Login {
  protected readonly session = inject(SessionStore);
  private readonly oidc = inject(OidcSecurityService);

  protected signIn(): void {
    this.oidc.authorize();
  }

  protected retry(): void {
    location.reload();
  }
}
