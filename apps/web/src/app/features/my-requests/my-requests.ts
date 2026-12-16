import { ChangeDetectionStrategy, Component, computed, effect, inject, signal } from '@angular/core';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { TagModule } from 'primeng/tag';
import { firstValueFrom } from 'rxjs';

import { CorrectionRequest, DecisionKind, DefaultService as WorktimeApi } from '../../../api/worktime';
import { ChangesService } from '../../core/changes';
import { SessionStore } from '../../core/session.store';
import { describe } from './requests';

const stateTexts: Record<string, () => string> = {
  submitted: () => $localize`:@@request.submitted:Submitted`,
  approved: () => $localize`:@@request.approved:Approved`,
  rejected: () => $localize`:@@request.rejected:Rejected`,
  withdrawn: () => $localize`:@@request.withdrawn:Withdrawn`,
};

export const PAGE = 100;

@Component({
  selector: 'cw-my-requests',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, MessageModule, TagModule],
  template: `
    <section class="requests">
      <h1 i18n="@@myRequests.title">My correction requests</h1>
      @if (error()) {
        <p-message severity="error">{{ error() }}</p-message>
      }
      @for (r of mine(); track r.id) {
        <article class="request" data-test="request">
          <header>
            <p-tag
              [value]="stateText(r.state)"
              [severity]="r.state === 'rejected' ? 'danger' : r.state === 'approved' ? 'success' : 'info'"
            />
            <strong>{{ describe(r) }}</strong>
          </header>
          <p>{{ r.reason }}</p>
          <small>{{ r.createdAt.slice(0, 16).replace('T', ' ') }}</small>
          @if (r.rejectionReason) {
            <p class="rejection" data-test="rejection">
              <span i18n="@@myRequests.rejectedBecause">Rejected because:</span> {{ r.rejectionReason }}
            </p>
          }
          @if (r.state === 'submitted') {
            <p-button label="Withdraw" [text]="true" (onClick)="withdraw(r)" i18n-label="@@myRequests.withdraw" />
          }
        </article>
      } @empty {
        <p i18n="@@myRequests.empty">No requests yet. File one from a problem on My day.</p>
      }
      @if (next()) {
        <p-button label="More" [text]="true" (onClick)="load(false)" i18n-label="@@myRequests.more" />
      }
    </section>
  `,
  styles: `
    .requests {
      display: grid;
      gap: 0.75rem;
      max-width: 48rem;
      padding: 1rem;
    }
    .request {
      display: grid;
      gap: 0.25rem;
      padding: 0.75rem;
      border: 1px solid var(--cw-track);
    }
    .request header {
      display: flex;
      gap: 0.5rem;
      align-items: center;
    }
    .request p {
      margin: 0;
    }
  `,
})
export class MyRequests {
  private readonly api = inject(WorktimeApi);
  private readonly session = inject(SessionStore);
  private readonly changes = inject(ChangesService);

  protected readonly items = signal<CorrectionRequest[]>([]);
  protected readonly next = signal<string | null>(null);
  protected readonly error = signal('');
  protected readonly mine = computed(() => this.items().filter((r) => r.personId === this.session.person()?.personId));

  constructor() {
    effect((cleanup) => {
      const id = this.session.person()?.personId;
      if (!id) {
        return;
      }
      void this.load(true);
      const sub = this.changes.watch('worktime', [id]).subscribe((e) => {
        if (e.event === 'changed') {
          void this.load(true);
        }
      });
      cleanup(() => sub.unsubscribe());
    });
  }

  async load(reset: boolean): Promise<void> {
    try {
      const page = await firstValueFrom(
        this.api.listRequests({ limit: PAGE, cursor: reset ? undefined : (this.next() ?? undefined) }),
      );
      this.items.set(reset ? page.items : [...this.items(), ...page.items]);
      this.next.set(page.nextCursor ?? null);
    } catch (e) {
      this.error.set(e instanceof Error ? e.message : String(e));
    }
  }

  protected async withdraw(r: CorrectionRequest): Promise<void> {
    try {
      await firstValueFrom(
        this.api.decide({ id: r.id, ifMatch: `"${r.version}"`, decision: { decision: DecisionKind.Withdraw } }),
      );
      await this.load(true);
    } catch (e) {
      this.error.set(e instanceof Error ? e.message : String(e));
    }
  }

  protected describe(r: CorrectionRequest): string {
    return describe(r.op);
  }

  protected stateText(state: string): string {
    return stateTexts[state]?.() ?? state;
  }
}
