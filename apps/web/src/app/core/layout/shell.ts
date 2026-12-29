import { ChangeDetectionStrategy, Component, DestroyRef, computed, effect, inject } from '@angular/core';
import { RouterLink, RouterLinkActive, RouterOutlet } from '@angular/router';
import { OidcSecurityService } from 'angular-auth-oidc-client';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';

import { MyDayStore } from '../../features/my-day/my-day.store';
import { Mark, MarkStatus } from '../../shared/ui/mark';
import { UnexpectedErrors } from '../errors';
import { InboxStore, REFRESH_MS, badge } from '../inbox.store';
import { SessionStore } from '../session.store';
import { sectionLabels, visibleMenu } from './menu';

@Component({
  selector: 'cw-shell',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterOutlet, RouterLink, RouterLinkActive, ButtonModule, MessageModule, Mark],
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
        <div class="frame">
          <nav class="menu" data-test="menu">
            @for (section of sections(); track section.section) {
              <h2>{{ labels[section.section] }}</h2>
              @for (item of section.items; track item.screen) {
                <a
                  [routerLink]="item.path"
                  routerLinkActive="active"
                  [routerLinkActiveOptions]="{ exact: item.path === '/' }"
                  >{{ item.label }}
                  @if (item.screen === 9 && inboxBadge()) {
                    <span class="badge" data-test="inbox-badge">{{ inboxBadge() }}</span>
                  }
                  @if (item.screen === 22 && accessBadge()) {
                    <span class="badge" data-test="access-badge">{{ accessBadge() }}</span>
                  }
                  @if (item.screen === 5 && swapBadge()) {
                    <span class="badge" data-test="swap-badge">{{ swapBadge() }}</span>
                  }
                </a>
              }
            }
          </nav>
          <main class="content">
            @if (inbox.mail()?.enabled === false) {
              <p-message severity="warn" data-test="mail-disabled" i18n="@@shell.mailDisabled"
                >E-mail notifications about sensitive operations are turned off. Check the Sensitive operations screen
                regularly.</p-message
              >
            }
            <router-outlet />
          </main>
        </div>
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
    .frame {
      display: grid;
      grid-template-columns: 14rem 1fr;
    }
    .menu {
      display: flex;
      flex-direction: column;
      gap: 0.25rem;
      padding: 1rem;
      border-right: 1px solid var(--cw-track);
    }
    .menu h2 {
      font-size: 0.8rem;
      text-transform: uppercase;
      margin: 0.75rem 0 0.25rem;
    }
    .menu a.active {
      font-weight: 600;
    }
    .badge {
      margin-left: 0.25rem;
      padding: 0 0.4rem;
      border-radius: 1rem;
      background: var(--p-primary-color);
      color: var(--p-primary-contrast-color);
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
  protected readonly inbox = inject(InboxStore);
  protected readonly labels = sectionLabels;
  protected readonly sections = computed(() => visibleMenu(this.session.person()?.permissions ?? []));
  protected readonly inboxBadge = computed(() => badge(this.inbox.total()));
  protected readonly accessBadge = computed(() => badge(this.inbox.access()));
  protected readonly swapBadge = computed(() => badge(this.inbox.incoming()));

  constructor() {
    effect(() => {
      if (this.session.status() === 'ready') {
        void this.inbox.refresh();
      }
    });
    const timer = setInterval(() => {
      if (this.session.status() === 'ready') {
        void this.inbox.refresh();
      }
    }, REFRESH_MS);
    inject(DestroyRef).onDestroy(() => clearInterval(timer));
  }

  protected readonly status = computed<MarkStatus>(() => this.day.presence().kind);
  protected readonly person = computed(() => {
    const p = this.session.person();
    return p ? `${p.firstName} ${p.lastName}` : '';
  });

  protected signOut(): void {
    this.oidc.logoff().subscribe();
  }
}
