import { ChangeDetectionStrategy, Component, OnInit, inject } from '@angular/core';
import { Router } from '@angular/router';
import { OidcSecurityService } from 'angular-auth-oidc-client';

import { authCheckUrl } from './core/auth/confirmation';
import { Shell } from './core/layout/shell';
import { SessionStore } from './core/session.store';

@Component({
  selector: 'cw-root',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [Shell],
  template: `<cw-shell />`,
})
export class App implements OnInit {
  private readonly oidc = inject(OidcSecurityService);
  private readonly session = inject(SessionStore);
  private readonly router = inject(Router);

  ngOnInit(): void {
    this.oidc.checkAuth(authCheckUrl(location)).subscribe({
      next: ({ isAuthenticated }) => {
        this.session.authChecked(isAuthenticated ? 'in' : 'out');
        if (isAuthenticated) {
          void this.session.load();
          if (location.pathname.startsWith('/callback')) {
            void this.router.navigateByUrl('/');
          }
        } else if (location.pathname.startsWith('/callback')) {
          void this.router.navigateByUrl('/login');
        }
      },
      error: () => this.session.authChecked('unavailable'),
    });
  }
}
