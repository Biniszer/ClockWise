import { ChangeDetectionStrategy, Component, DestroyRef, computed, effect, inject, signal } from '@angular/core';
import { rxResource, takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { RouterLink } from '@angular/router';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { TableModule } from 'primeng/table';
import { firstValueFrom, map, filter } from 'rxjs';

import { DefaultService as OrganizationApi } from '../../../api/organization';
import { DayType, GridEmployment, DefaultService as SchedulesApi, Warning } from '../../../api/schedules';
import { ChangesService } from '../../core/changes';
import { hasAny } from '../../core/permissions';
import { ApiProblem } from '../../core/problems';
import { SessionStore } from '../../core/session.store';
import { hoursAndMinutes } from '../../shared/format';
import { tree } from '../../shared/tree';
import { addDays } from '../my-period/period';
import { scheduleWarningText } from '../schedule/warnings';
import { CellView, cellKey, cellView, dayFrom, monthRange, splitKey, templateDays } from './grid';

@Component({
  selector: 'cw-department-schedule',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, MessageModule, RouterLink, TableModule],
  styles: `
    :host {
      display: block;
      padding: 1rem;
    }
    .row {
      display: flex;
      flex-wrap: wrap;
      gap: 0.5rem;
      align-items: center;
      margin: 0.5rem 0;
    }
    .cell {
      min-width: 5.5rem;
      font-size: 0.8rem;
      cursor: pointer;
      white-space: nowrap;
    }
    .cell.selected {
      outline: 2px solid var(--p-primary-color, #4f46e5);
    }
    .cell.draft {
      font-style: italic;
    }
    .cell.absent-approved {
      background: var(--p-yellow-100, #fef9c3);
    }
    .cell.absent-submitted {
      background: var(--p-yellow-50, #fefce8);
    }
    .cell.unavailable {
      background-image: repeating-linear-gradient(45deg, transparent 0 4px, rgba(0, 0, 0, 0.06) 4px 8px);
    }
    .cell.past {
      color: var(--p-text-muted-color, #6b7280);
      cursor: default;
    }
    .warn {
      color: var(--p-orange-700, #c2410c);
    }
  `,
  template: `
    <h1 i18n="@@departmentSchedule.title">Department schedules</h1>
    <div class="row">
      <select (change)="department.set($any($event.target).value || null)" data-test="department">
        <option value="" i18n="@@departmentSchedule.pick">— department —</option>
        @for (n of nodes(); track n.id) {
          <option [value]="n.id">{{ '— '.repeat(n.depth) }}{{ n.name }}</option>
        }
      </select>
      <input
        type="month"
        [value]="month()"
        (change)="month.set($any($event.target).value || month())"
        data-test="month"
      />
      <span i18n="@@departmentSchedule.orRange">or the dates of the settlement period</span>
      <input
        type="date"
        [value]="custom()?.from ?? ''"
        (change)="setCustom($any($event.target).value, custom()?.to)"
        data-test="range-from"
      />
      <input
        type="date"
        [value]="custom()?.to ?? ''"
        (change)="setCustom(custom()?.from, $any($event.target).value)"
        data-test="range-to"
      />
      <input
        type="search"
        placeholder="Surname"
        i18n-placeholder="@@departmentSchedule.filter"
        (input)="filter.set($any($event.target).value)"
        data-test="filter"
      />
      <a routerLink="/decisions" [queryParams]="{ kind: 'swap' }" i18n="@@departmentSchedule.swaps">Swaps to decide</a>
      @for (m of months(); track m.month) {
        <span data-test="month-state">{{ m.month }}: {{ monthStateText(m.state) }}</span>
      }
    </div>
    @if (error(); as e) {
      <p-message severity="error" data-test="error">{{ e }}</p-message>
    }

    @if (department()) {
      <p-table
        [value]="employments()"
        [scrollable]="true"
        scrollHeight="60vh"
        [virtualScroll]="true"
        [virtualScrollItemSize]="44"
        dataKey="employmentId"
        data-test="grid"
      >
        <ng-template #header>
          <tr>
            <th pFrozenColumn i18n="@@department.person">Person</th>
            @for (d of dates(); track d) {
              <th>{{ +d.slice(8) }}</th>
            }
            <th i18n="@@departmentSchedule.summary">Hours / norm</th>
          </tr>
        </ng-template>
        <ng-template #body let-e>
          <tr>
            <td pFrozenColumn>{{ e.lastName }} {{ e.firstName }}</td>
            @for (d of dates(); track d) {
              @let c = cell(e, d);
              <td
                class="cell"
                [class.selected]="selected().has(key(e.employmentId, d))"
                [class.draft]="c.draft"
                [class.absent-approved]="c.absent === 'approved'"
                [class.absent-submitted]="c.absent === 'submitted'"
                [class.unavailable]="c.unavailable"
                [class.past]="locked(d)"
                [attr.data-cell]="key(e.employmentId, d)"
                (click)="toggle(e.employmentId, d)"
              >
                {{ c.busy ? busyText : c.text }}{{ c.changed ? ' *' : '' }}
                @if (c.warnings) {
                  <span class="warn">⚠{{ c.warnings }}</span>
                }
              </td>
            }
            <td>
              {{ hoursAndMinutes(e.summary.plannedMinutes) }}
              @if (e.summary.normMinutes !== undefined) {
                / {{ hoursAndMinutes(e.summary.normMinutes) }}
              }
              @if (e.summary.warnings) {
                <span class="warn">⚠{{ e.summary.warnings }}</span>
              }
            </td>
          </tr>
        </ng-template>
      </p-table>

      <div class="row" data-test="edit">
        <strong i18n="@@departmentSchedule.selected">Selected: {{ selected().size }}</strong>
        <select #type data-test="day-type">
          <option value="work" i18n="@@departmentSchedule.work">work</option>
          <option value="day_off" i18n="@@departmentSchedule.dayOff">day off</option>
          <option value="sunday_holiday" i18n="@@departmentSchedule.holiday">Sunday / holiday</option>
        </select>
        <input #shifts placeholder="06:00-14:00/15" data-test="shifts" />
        <p-button
          label="Set"
          [disabled]="selected().size === 0"
          (onClick)="setDays($any(type.value), shifts.value)"
          data-test="set"
          i18n-label="@@departmentSchedule.set"
        />
        <p-button
          label="Discard drafts"
          [text]="true"
          [disabled]="selected().size === 0"
          (onClick)="discard()"
          i18n-label="@@departmentSchedule.discard"
        />
        <p-button
          label="Clear selection"
          [text]="true"
          (onClick)="clearSelection()"
          i18n-label="@@departmentSchedule.clear"
        />
      </div>
      <div class="row" data-test="template">
        <select #template data-test="template-select">
          @for (t of templateList(); track t.id) {
            <option [value]="t.id">{{ t.name }}</option>
          }
        </select>
        <label>
          <span i18n="@@departmentSchedule.offset">offset (days)</span>
          <input #offset type="number" value="0" style="width: 4rem" data-test="offset" />
        </label>
        <p-button
          label="Apply template to selected people"
          [disabled]="selected().size === 0"
          (onClick)="applyTemplate(template.value, offset.valueAsNumber)"
          data-test="apply-template"
          i18n-label="@@departmentSchedule.applyTemplate"
        />
      </div>
      <form class="row" (submit)="createTemplate($event)" data-test="new-template">
        <input name="name" required placeholder="Template name" i18n-placeholder="@@departmentSchedule.templateName" />
        <textarea
          name="days"
          required
          rows="3"
          placeholder="06:00-14:00/15&#10;off&#10;14:00-22:00"
          data-test="template-days"
        ></textarea>
        <p-button type="submit" label="Save template" [text]="true" i18n-label="@@departmentSchedule.saveTemplate" />
      </form>
      <form class="row" (submit)="copy($event)" data-test="copy">
        <span i18n="@@departmentSchedule.copy">Copy</span>
        <input type="date" name="sourceFrom" required />
        <input type="date" name="sourceTo" required />
        <span>→</span>
        <input type="date" name="targetFrom" required />
        <p-button type="submit" label="Copy period" [text]="true" i18n-label="@@departmentSchedule.copyPeriod" />
      </form>
      <div class="row">
        <p-button
          label="Publish month"
          (onClick)="publish(false)"
          data-test="publish"
          i18n-label="@@departmentSchedule.publish"
        />
        @if (publishWarnings().length > 0 && !collision()) {
          <p-button
            label="Publish despite the warnings"
            severity="warn"
            (onClick)="publish(true)"
            data-test="publish-anyway"
            i18n-label="@@departmentSchedule.publishAnyway"
          />
        }
      </div>
      @if (collision()) {
        <p-message severity="error" data-test="collision" i18n="@@departmentSchedule.collision"
          >Publication blocked: shifts collide.</p-message
        >
      }
      @if (published()) {
        <p-message severity="success" data-test="published" i18n="@@departmentSchedule.published">Published.</p-message>
      }
      <ul data-test="warnings">
        @for (w of shownWarnings(); track $index) {
          <li class="warn">{{ nameOf(w.employmentId) }} — {{ warningText(w) }}</li>
        }
      </ul>
    }
  `,
})
export class DepartmentSchedule {
  private readonly api = inject(SchedulesApi);
  private readonly organization = inject(OrganizationApi);
  private readonly session = inject(SessionStore);
  private readonly today = new Date().toISOString().slice(0, 10);
  readonly hoursAndMinutes = hoursAndMinutes;
  readonly warningText = scheduleWarningText;
  readonly key = cellKey;
  readonly busyText = $localize`:@@departmentSchedule.busy:taken (other employment)`;
  private readonly dayOffText = $localize`:@@departmentSchedule.dayOffShort:off`;
  private readonly holidayText = $localize`:@@departmentSchedule.holidayShort:holiday`;
  readonly department = signal<string | null>(null);
  readonly month = signal(this.today.slice(0, 7));
  readonly selected = signal(new Set<string>());
  readonly publishWarnings = signal<Warning[]>([]);
  readonly collision = signal(false);
  readonly published = signal(false);
  readonly error = signal<string | null>(null);
  private readonly version = signal(0);
  private readonly canEditPast = computed(() =>
    hasAny(this.session.person()?.permissions ?? [], ['schedule.edit_past']),
  );

  private readonly departments = rxResource({ stream: () => this.organization.listDepartments() });
  readonly nodes = computed(() => tree(this.departments.hasValue() ? this.departments.value() : [], this.today));
  readonly custom = signal<{ from?: string; to?: string } | null>(null);
  readonly range = computed(() => {
    const c = this.custom();
    if (c?.from && c.to && c.from <= c.to) {
      const dates: string[] = [];
      for (let d = c.from; d <= c.to; d = addDays(d, 1)) {
        dates.push(d);
      }
      return { from: c.from, to: c.to, dates };
    }
    return monthRange(this.month());
  });
  readonly dates = computed(() => this.range().dates);
  readonly grid = rxResource({
    params: () => {
      const id = this.department();
      return id ? { id, ...this.range(), v: this.version() } : undefined;
    },
    stream: ({ params }) =>
      this.api.getDepartmentSchedule({ departmentId: params.id, from: params.from, to: params.to }),
  });
  readonly filter = signal('');
  private readonly allEmployments = computed(() => (this.grid.hasValue() ? this.grid.value().employments : []));
  readonly employments = computed(() => {
    const q = this.filter().trim().toLowerCase();
    return q
      ? this.allEmployments().filter((e) => `${e.lastName} ${e.firstName}`.toLowerCase().includes(q))
      : this.allEmployments();
  });
  readonly months = computed(() => (this.grid.hasValue() ? this.grid.value().months : []));
  readonly templates = rxResource({ stream: () => this.api.listTemplates().pipe(map((t) => t.templates)) });
  readonly templateList = computed(() => (this.templates.hasValue() ? this.templates.value() : []));
  readonly shownWarnings = computed(() =>
    this.publishWarnings().length > 0
      ? this.publishWarnings()
      : this.allEmployments().flatMap((e) => e.days.flatMap((d) => d.warnings)),
  );

  constructor() {
    const changes = inject(ChangesService);
    const destroy = inject(DestroyRef);
    effect((cleanup) => {
      const persons = [...new Set(this.allEmployments().map((e) => e.personId))].slice(0, 500);
      if (persons.length === 0) {
        return;
      }
      const bump = () => this.version.update((v) => v + 1);
      const subs = (['schedules', 'absences'] as const).map((s) =>
        changes
          .watch(s, persons)
          .pipe(
            filter((e) => e.event === 'changed'),
            takeUntilDestroyed(destroy),
          )
          .subscribe(bump),
      );
      cleanup(() => subs.forEach((s) => s.unsubscribe()));
    });
  }

  monthStateText(s: string): string {
    return (
      {
        empty: $localize`:@@monthState.empty:empty`,
        draft: $localize`:@@monthState.draft:draft`,
        published: $localize`:@@monthState.published:published`,
        published_with_draft: $localize`:@@monthState.publishedWithDraft:published, with changes in draft`,
      }[s] ?? s
    );
  }

  cell(e: GridEmployment, date: string): CellView {
    return cellView(
      e.days.find((d) => d.date === date),
      this.dayOffText,
      this.holidayText,
    );
  }

  nameOf(employmentId: string): string {
    const e = this.allEmployments().find((x) => x.employmentId === employmentId);
    return e ? `${e.lastName} ${e.firstName}` : employmentId;
  }

  setCustom(from?: string, to?: string): void {
    this.custom.set(from || to ? { from: from || undefined, to: to || undefined } : null);
  }

  createTemplate(event: Event): Promise<void> {
    event.preventDefault();
    const form = event.target as HTMLFormElement;
    const data = new FormData(form);
    const days = templateDays(String(data.get('days')));
    if (!days) {
      this.error.set(
        $localize`:@@departmentSchedule.badTemplate:One day per line: shifts like 06:00-14:00/15 or "off".`,
      );
      return Promise.resolve();
    }
    return this.run(async () => {
      await firstValueFrom(this.api.createTemplate({ templateInput: { name: String(data.get('name')).trim(), days } }));
      form.reset();
      this.templates.reload();
    });
  }

  clearSelection(): void {
    this.selected.set(new Set());
  }

  locked(date: string): boolean {
    return date < this.today && !this.canEditPast();
  }

  toggle(employmentId: string, date: string): void {
    if (this.locked(date)) {
      return;
    }
    const next = new Set(this.selected());
    const k = cellKey(employmentId, date);
    if (!next.delete(k)) {
      next.add(k);
    }
    this.selected.set(next);
  }

  setDays(dayType: DayType, shifts: string): Promise<void> {
    const day = dayFrom(dayType, shifts);
    if (!day) {
      this.error.set(
        $localize`:@@departmentSchedule.badShifts:Write shifts as 06:00-14:00/15, more separated by commas.`,
      );
      return Promise.resolve();
    }
    return this.run(async () => {
      await firstValueFrom(
        this.api.saveDrafts({ draftDays: { days: [...this.selected()].map((k) => ({ ...splitKey(k), day })) } }),
      );
      this.selected.set(new Set());
    });
  }

  discard(): Promise<void> {
    return this.run(async () => {
      await firstValueFrom(this.api.discardDrafts({ draftKeys: { days: [...this.selected()].map(splitKey) } }));
      this.selected.set(new Set());
    });
  }

  applyTemplate(templateId: string, offset: number): Promise<void> {
    const employments = [...new Set([...this.selected()].map((k) => splitKey(k).employmentId))].map((employmentId) => ({
      employmentId,
      offset: Number.isFinite(offset) ? offset : 0,
    }));
    const { from, to } = this.range();
    return this.run(async () => {
      await firstValueFrom(
        this.api.applyTemplate({ templateId, templateApplication: { from, to, cycleStart: from, employments } }),
      );
      this.selected.set(new Set());
    });
  }

  copy(event: Event): Promise<void> {
    event.preventDefault();
    const data = new FormData(event.target as HTMLFormElement);
    const department = this.department();
    return this.run(async () => {
      await firstValueFrom(
        this.api.copyPeriod({
          periodCopy: {
            departmentId: department ?? undefined,
            sourceFrom: String(data.get('sourceFrom')),
            sourceTo: String(data.get('sourceTo')),
            targetFrom: String(data.get('targetFrom')),
          },
        }),
      );
    });
  }

  publish(acceptWarnings: boolean): Promise<void> {
    const departmentId = this.department();
    if (!departmentId) {
      return Promise.resolve();
    }
    const { from, to } = this.range();
    this.published.set(false);
    this.collision.set(false);
    return this.run(async () => {
      try {
        await firstValueFrom(this.api.publish({ departmentId, publicationRequest: { from, to, acceptWarnings } }));
        this.publishWarnings.set([]);
        this.published.set(true);
      } catch (e) {
        const body = e instanceof ApiProblem ? (e.body as { warnings?: Warning[] } | undefined) : undefined;
        if (e instanceof ApiProblem && (e.code === 'warnings_not_accepted' || e.code === 'collision')) {
          this.publishWarnings.set(body?.warnings ?? []);
          this.collision.set(e.code === 'collision');
          return;
        }
        throw e;
      }
    });
  }

  private async run(action: () => Promise<void>): Promise<void> {
    this.error.set(null);
    try {
      await action();
      this.version.update((v) => v + 1);
    } catch (e) {
      this.error.set(e instanceof ApiProblem ? e.message : String(e));
    }
  }
}
