import { ChangeDetectionStrategy, Component, computed, inject, input, signal } from '@angular/core';
import { rxResource } from '@angular/core/rxjs-interop';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { Observable, firstValueFrom } from 'rxjs';

import {
  AssignPolicy,
  AssignResult,
  PolicyImpact,
  PolicySummary,
  TimelineEntry,
  DefaultService as WorktimeApi,
} from '../../../api/worktime';
import { hasAny } from '../../core/permissions';
import { ApiProblem } from '../../core/problems';
import { SessionStore } from '../../core/session.store';

export interface AssignmentTarget {
  kind: 'department' | 'employment';
  id: string;
}

export function isImpact(result: AssignResult): result is PolicyImpact {
  return !Array.isArray(result);
}

@Component({
  selector: 'cw-policy-assignment',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, MessageModule],
  styles: `
    .row {
      display: flex;
      flex-wrap: wrap;
      gap: 0.5rem;
      align-items: center;
      margin: 0.25rem 0;
    }
    ul {
      margin: 0.25rem 0;
      padding-left: 1.25rem;
    }
  `,
  template: `
    <ul data-test="timeline">
      @for (e of (timeline.hasValue() ? timeline.value() : undefined) ?? []; track e.from) {
        <li>
          {{ e.from }} – {{ e.until ?? '…' }}: <strong>{{ nameOf(e.policyId) }}</strong>
        </li>
      } @empty {
        <li i18n="@@policyAssignment.none">No policy assigned.</li>
      }
    </ul>
    <form class="row" (submit)="assign($event)">
      <select name="policy" data-test="assign-policy">
        <option value="" i18n="@@policyAssignment.clear">— no override / no policy —</option>
        @for (p of policies(); track p.id) {
          <option [value]="p.id">{{ p.name }}</option>
        }
      </select>
      <input type="date" name="from" required [min]="minDate()" [value]="today" data-test="assign-from" />
      <p-button
        type="submit"
        label="Assign"
        [disabled]="busy()"
        data-test="assign"
        i18n-label="@@policyAssignment.assign"
      />
    </form>
    @if (impact(); as i) {
      <p-message severity="warn" data-test="assign-impact" i18n="@@policyAssignment.impact"
        >The past change touches {{ i.affectedEmployments }} employments and {{ i.closedPeriods }} closed periods (they
        will be marked changed after closing).</p-message
      >
      <p-button
        label="Assign anyway"
        severity="warn"
        (onClick)="confirm()"
        data-test="assign-confirm"
        i18n-label="@@policyAssignment.confirm"
      />
    }
    @if (error(); as e) {
      <p-message severity="error">{{ e }}</p-message>
    }
  `,
})
export class PolicyAssignment {
  private readonly worktime = inject(WorktimeApi);
  private readonly session = inject(SessionStore);
  readonly target = input.required<AssignmentTarget>();
  readonly policies = input.required<readonly PolicySummary[]>();
  readonly today = new Date().toISOString().slice(0, 10);
  readonly impact = signal<PolicyImpact | null>(null);
  readonly error = signal<string | null>(null);
  readonly busy = signal(false);
  private pending: AssignPolicy | null = null;
  readonly minDate = computed(() =>
    hasAny(this.session.person()?.permissions ?? [], ['policy.edit_past']) ? null : this.today,
  );

  readonly timeline = rxResource({
    params: () => this.target(),
    stream: ({ params }): Observable<TimelineEntry[]> =>
      params.kind === 'department'
        ? this.worktime.departmentTimeline({ id: params.id })
        : this.worktime.employmentTimeline({ id: params.id }),
  });

  nameOf(id: string | null | undefined): string {
    return id ? (this.policies().find((p) => p.id === id)?.name ?? id) : '—';
  }

  assign(event: Event): Promise<void> {
    event.preventDefault();
    const data = new FormData(event.target as HTMLFormElement);
    const body: AssignPolicy = { from: String(data.get('from')), policyId: String(data.get('policy')) || null };
    return this.send(body, body.from < this.today);
  }

  confirm(): Promise<void> {
    const impact = this.impact();
    return this.pending && impact
      ? this.send({ ...this.pending, acknowledgedImpact: impact }, false)
      : Promise.resolve();
  }

  private async send(body: AssignPolicy, dryRun: boolean): Promise<void> {
    const { kind, id } = this.target();
    this.busy.set(true);
    this.error.set(null);
    try {
      const request = { id, assignPolicy: body, dryRun: dryRun || undefined };
      const result = await firstValueFrom(
        kind === 'department' ? this.worktime.assignDepartment(request) : this.worktime.assignEmployment(request),
      );
      if (isImpact(result)) {
        this.pending = body;
        this.impact.set(result);
        return;
      }
      this.pending = null;
      this.impact.set(null);
      this.timeline.reload();
    } catch (e) {
      this.error.set(e instanceof ApiProblem ? e.message : String(e));
    } finally {
      this.busy.set(false);
    }
  }
}
