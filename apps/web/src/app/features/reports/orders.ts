import { DestroyRef, ChangeDetectionStrategy, Component, computed, inject, signal } from '@angular/core';
import { rxResource, takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { firstValueFrom, map, filter } from 'rxjs';

import { DefaultService as OrganizationApi } from '../../../api/organization';
import { Format, Report, DefaultService as ReportsService, Rows } from '../../../api/reports';
import { ChangesService } from '../../core/changes';
import { ApiProblem } from '../../core/problems';
import { download } from '../../shared/download';
import { tree } from '../../shared/tree';

export const SCREEN_LIMIT = 10_000;

export function daysLeft(expiresAt: string, now: Date): number {
  return Math.max(0, Math.ceil((Date.parse(expiresAt) - now.getTime()) / 86_400_000));
}

export function cellText(cell: { text?: string; number?: number }): string {
  return cell.text ?? (cell.number === undefined ? '' : String(cell.number));
}

const stateTexts: Record<string, () => string> = {
  queued: () => $localize`:@@reports.queued:queued`,
  running: () => $localize`:@@reports.running:running`,
  done: () => $localize`:@@reports.done:ready`,
  failed: () => $localize`:@@reports.failed:failed`,
};

@Component({
  selector: 'cw-report-orders',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, MessageModule],
  template: `
    <form class="row" (submit)="order($event)" data-test="order">
      <select name="template" required data-test="order-template">
        @for (t of (templates.hasValue() ? templates.value() : undefined) ?? []; track t.id) {
          <option [value]="t.id">{{ t.name }}</option>
        }
      </select>
      <input type="date" name="from" required data-test="order-from" />
      <input type="date" name="to" required data-test="order-to" />
      <select name="department" data-test="order-department">
        <option value="" i18n="@@reports.allInScope">— everyone in my scope —</option>
        @for (n of nodes(); track n.id) {
          <option [value]="n.id">{{ '— '.repeat(n.depth) }}{{ n.name }}</option>
        }
      </select>
      <p-button type="submit" label="Order" data-test="order-submit" i18n-label="@@reports.order" />
    </form>
    @if (error(); as e) {
      <p-message severity="error" data-test="error">{{ e }}</p-message>
    }
    <table data-test="my-reports">
      <thead>
        <tr>
          <th i18n="@@reports.template">Template</th>
          <th i18n="@@reports.range">Range</th>
          <th i18n="@@reports.state">State</th>
          <th i18n="@@reports.rows">Rows</th>
          <th i18n="@@reports.expires">Expires</th>
          <th></th>
        </tr>
      </thead>
      <tbody>
        @for (r of (reports.hasValue() ? reports.value() : undefined) ?? []; track r.id) {
          <tr [attr.data-test]="'report-' + r.state">
            <td>{{ r.templateName }}</td>
            <td>{{ r.from }} – {{ r.to }}</td>
            <td>{{ stateText(r.state) }} {{ r.error ?? '' }}</td>
            <td>{{ r.rows ?? '' }}</td>
            <td i18n="@@reports.expiresIn">in {{ daysLeft(r.expiresAt) }} days</td>
            <td>
              @if (r.state === 'done') {
                <p-button label="Show" [text]="true" (onClick)="open(r)" data-test="show" i18n-label="@@reports.show" />
                @for (f of formats; track f) {
                  <p-button
                    [label]="f.toUpperCase()"
                    [text]="true"
                    [disabled]="tooBig(r, f)"
                    (onClick)="file(r, f)"
                    [attr.data-test]="'file-' + f"
                  />
                }
                @if ((r.rows ?? 0) > limit) {
                  <span class="muted" data-test="too-big" i18n="@@reports.tooBig"
                    >HTML and PDF up to 10 000 rows — use CSV or XLSX.</span
                  >
                }
              }
            </td>
          </tr>
        }
      </tbody>
    </table>
    @if (shown(); as s) {
      <h3>{{ s.report.templateName }} ({{ s.rows.total }})</h3>
      <table data-test="rows">
        <thead>
          <tr>
            @for (c of s.rows.columns; track c.id) {
              <th>{{ c.label }}</th>
            }
          </tr>
        </thead>
        <tbody>
          @for (row of s.rows.rows; track $index) {
            <tr [class.total]="row.kind !== 'row'">
              @for (c of row.cells; track $index) {
                <td>{{ cellText(c) }}</td>
              }
            </tr>
          }
        </tbody>
      </table>
      <div class="row">
        <p-button
          label="Previous"
          [text]="true"
          [disabled]="cursors().length === 0"
          (onClick)="previous()"
          i18n-label="@@reports.previous"
        />
        <p-button
          label="Next"
          [text]="true"
          [disabled]="!s.rows.nextCursor"
          (onClick)="next()"
          data-test="next"
          i18n-label="@@reports.next"
        />
      </div>
    }
  `,
  styles: `
    .row {
      display: flex;
      flex-wrap: wrap;
      gap: 0.5rem;
      align-items: center;
      margin: 0.5rem 0;
    }
    table {
      border-collapse: collapse;
      width: 100%;
    }
    th,
    td {
      text-align: left;
      padding: 0.25rem 0.5rem;
      border-bottom: 1px solid var(--cw-track);
    }
    tr.total {
      font-weight: 600;
    }
    .muted {
      color: var(--p-text-muted-color, #6b7280);
    }
  `,
})
export class ReportOrders {
  private readonly api = inject(ReportsService);
  private readonly organization = inject(OrganizationApi);
  readonly formats: readonly Format[] = [Format.Csv, Format.Xlsx, Format.Html, Format.Pdf];
  readonly limit = SCREEN_LIMIT;
  readonly cellText = cellText;
  readonly stateText = (s: string) => stateTexts[s]?.() ?? s;
  readonly error = signal<string | null>(null);
  readonly shown = signal<{ report: Report; rows: Rows } | null>(null);
  readonly cursors = signal<string[]>([]);
  private cursor: string | undefined;
  private readonly today = new Date().toISOString().slice(0, 10);

  readonly templates = rxResource({ stream: () => this.api.listTemplates().pipe(map((t) => t.items)) });
  private readonly departments = rxResource({ stream: () => this.organization.listDepartments() });
  readonly nodes = computed(() =>
    tree((this.departments.hasValue() ? this.departments.value() : undefined) ?? [], this.today),
  );
  readonly reports = rxResource({ stream: () => this.api.listReports({}).pipe(map((r) => r.items)) });

  constructor() {
    inject(ChangesService)
      .watch('reports', [])
      .pipe(
        filter((e) => e.event === 'changed'),
        takeUntilDestroyed(inject(DestroyRef)),
      )
      .subscribe(() => this.reports.reload());
  }

  daysLeft(expiresAt: string): number {
    return daysLeft(expiresAt, new Date());
  }

  tooBig(r: Report, f: Format): boolean {
    return (f === Format.Html || f === Format.Pdf) && (r.rows ?? 0) > SCREEN_LIMIT;
  }

  order(event: Event): Promise<void> {
    event.preventDefault();
    const data = new FormData(event.target as HTMLFormElement);
    const department = String(data.get('department'));
    return this.run(async () => {
      await firstValueFrom(
        this.api.orderReport({
          reportInput: {
            templateId: String(data.get('template')),
            from: String(data.get('from')),
            to: String(data.get('to')),
            filters: department
              ? { departments: [{ id: department, subtree: true }], personIds: [], employmentIds: [] }
              : undefined,
          },
        }),
      );
      this.reports.reload();
    });
  }

  open(report: Report): Promise<void> {
    this.cursors.set([]);
    this.cursor = undefined;
    return this.page(report, undefined);
  }

  next(): Promise<void> {
    const s = this.shown();
    if (!s?.rows.nextCursor) {
      return Promise.resolve();
    }
    this.cursors.set([...this.cursors(), this.cursor ?? '']);
    return this.page(s.report, s.rows.nextCursor);
  }

  previous(): Promise<void> {
    const s = this.shown();
    const stack = [...this.cursors()];
    const back = stack.pop();
    this.cursors.set(stack);
    return s ? this.page(s.report, back || undefined) : Promise.resolve();
  }

  file(r: Report, format: Format): Promise<void> {
    return this.run(async () => {
      download(await firstValueFrom(this.api.reportFile({ id: r.id, format })), `${r.templateName}.${format}`);
    });
  }

  private page(report: Report, cursor: string | undefined): Promise<void> {
    return this.run(async () => {
      const rows = await firstValueFrom(this.api.reportRows({ id: report.id, cursor, limit: 100 }));
      this.cursor = cursor;
      this.shown.set({ report, rows });
    });
  }

  private async run(action: () => Promise<void>): Promise<void> {
    this.error.set(null);
    try {
      await action();
    } catch (e) {
      this.error.set(e instanceof ApiProblem ? e.message : String(e));
    }
  }
}
