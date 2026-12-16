import { ChangeDetectionStrategy, Component, computed, inject, signal } from '@angular/core';
import { rxResource } from '@angular/core/rxjs-interop';
import { RouterLink } from '@angular/router';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { firstValueFrom, map } from 'rxjs';

import { MEASURES } from '../../../api/measures';
import { DefaultService as OrganizationApi } from '../../../api/organization';
import {
  BlockedItem,
  Export,
  ExportColumn,
  ExportDefinition,
  ExportDefinitionCsvSeparatorEnum,
  ExportDefinitionDecimalSeparatorEnum,
  ExportFormat,
  ExportNumbers,
  ExportSource,
  ExportTemplate,
  DefaultService as ReportsService,
} from '../../../api/reports';
import { ApiProblem } from '../../core/problems';
import { download } from '../../shared/download';
import { measureText } from '../../shared/format';
import { tree } from '../../shared/tree';

export function blockedOf(e: unknown): BlockedItem[] {
  const body = e instanceof ApiProblem && e.code === 'export_blocked' ? (e.body as { items?: BlockedItem[] }) : null;
  return body?.items ?? [];
}

export function emptyDefinition(): ExportDefinition {
  return {
    format: ExportFormat.Csv,
    numbers: ExportNumbers.Hours,
    decimalSeparator: ExportDefinitionDecimalSeparatorEnum.Comma,
    csvSeparator: ExportDefinitionCsvSeparatorEnum.Semicolon,
    csvHeader: true,
    columns: [
      { source: ExportSource.EmployeeNumber, code: 'NR' },
      { source: ExportSource.Measure, measure: 'worked', code: 'GODZ' },
    ],
  };
}

const blockTexts: Record<string, () => string> = {
  not_closed: () => $localize`:@@exports.notClosed:not closed`,
  reopened: () => $localize`:@@exports.reopened:reopened`,
  changed_after_close: () => $localize`:@@exports.changedAfterClose:changed after closing`,
};

@Component({
  selector: 'cw-payroll-exports',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, MessageModule, RouterLink],
  styles: `
    .row {
      display: flex;
      flex-wrap: wrap;
      gap: 0.5rem;
      align-items: center;
      margin: 0.5rem 0;
    }
    fieldset {
      border: 1px solid var(--cw-track);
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
    textarea {
      width: 100%;
      min-height: 8rem;
      font-family: monospace;
    }
  `,
  template: `
    <fieldset>
      <legend i18n="@@exports.template">Export template</legend>
      <div class="row">
        <select (change)="pick($any($event.target).value)" data-test="export-template-select">
          <option value="" i18n="@@exports.newTemplate">— new template —</option>
          @for (t of (templates.hasValue() ? templates.value() : undefined) ?? []; track t.id) {
            <option [value]="t.id" [selected]="t.id === editing()?.id">{{ t.name }}</option>
          }
        </select>
        <input
          placeholder="Name"
          i18n-placeholder="@@exports.name"
          [value]="name()"
          (input)="name.set($any($event.target).value)"
          data-test="export-name"
        />
        <select [value]="definition().format" (change)="patch({ format: $any($event.target).value })">
          <option value="csv">CSV</option>
          <option value="xml">XML</option>
        </select>
        <select [value]="definition().numbers" (change)="patch({ numbers: $any($event.target).value })">
          <option value="hours" i18n="@@exports.hours">hours</option>
          <option value="minutes" i18n="@@exports.minutes">minutes</option>
        </select>
        <select
          [value]="definition().decimalSeparator"
          (change)="patch({ decimalSeparator: $any($event.target).value })"
        >
          <option value=",">1,5</option>
          <option value=".">1.5</option>
        </select>
        @if (definition().format === 'csv') {
          <select [value]="definition().csvSeparator" (change)="patch({ csvSeparator: $any($event.target).value })">
            <option value="semicolon">;</option>
            <option value="comma">,</option>
            <option value="tab">TAB</option>
          </select>
          <label>
            <input
              type="checkbox"
              [checked]="definition().csvHeader"
              (change)="patch({ csvHeader: !definition().csvHeader })"
            />
            <span i18n="@@exports.header">Header row</span>
          </label>
        }
      </div>
      @for (c of definition().columns; track $index; let i = $index) {
        <div class="row">
          <select [value]="c.source" (change)="column(i, { source: $any($event.target).value })">
            @for (s of sources; track s) {
              <option [value]="s">{{ sourceText(s) }}</option>
            }
          </select>
          @if (c.source === 'measure') {
            <select [value]="c.measure" (change)="column(i, { measure: $any($event.target).value })">
              @for (m of measures; track m) {
                <option [value]="m">{{ measureText(m) }}</option>
              }
            </select>
          }
          <input
            placeholder="Payroll code"
            i18n-placeholder="@@exports.code"
            [value]="c.code"
            (input)="column(i, { code: $any($event.target).value })"
          />
          <p-button icon="pi pi-trash" [text]="true" severity="danger" (onClick)="removeColumn(i)" />
        </div>
      }
      <p-button label="Add column" [text]="true" (onClick)="addColumn()" i18n-label="@@exports.addColumn" />
      @if (definition().format === 'xml') {
        <textarea
          [value]="definition().xmlTemplate ?? ''"
          (input)="patch({ xmlTemplate: $any($event.target).value })"
        ></textarea>
      }
      <p-button
        label="Save template"
        [disabled]="!name()"
        (onClick)="saveTemplate()"
        data-test="save-export-template"
        i18n-label="@@exports.saveTemplate"
      />
    </fieldset>

    <form class="row" (submit)="run($event)" data-test="run-export">
      <select name="template" required data-test="run-template">
        @for (t of (templates.hasValue() ? templates.value() : undefined) ?? []; track t.id) {
          <option [value]="t.id">{{ t.name }}</option>
        }
      </select>
      <label>
        <span i18n="@@exports.periodContaining">Period containing</span>
        <input type="date" name="day" required data-test="run-day" />
      </label>
      <select name="department">
        <option value="" i18n="@@reports.allInScope">— everyone in my scope —</option>
        @for (n of nodes(); track n.id) {
          <option [value]="n.id">{{ '— '.repeat(n.depth) }}{{ n.name }}</option>
        }
      </select>
      <p-button type="submit" label="Run export" data-test="run-submit" i18n-label="@@exports.run" />
    </form>
    @if (error(); as e) {
      <p-message severity="error" data-test="error">{{ e }}</p-message>
    }
    @if (blocked().length > 0) {
      <p-message severity="warn" data-test="blocked">
        <span i18n="@@exports.blocked">The export waits for closings:</span>
        <a routerLink="/closings" i18n="@@exports.toClosings">open Periods and closings</a>
      </p-message>
      <ul>
        @for (b of blocked(); track b.employmentId) {
          <li>{{ b.personId }}: {{ blockText(b.reason) }}</li>
        }
      </ul>
    }

    <h3 i18n="@@exports.history">History</h3>
    <table data-test="export-history">
      <thead>
        <tr>
          <th i18n="@@exports.template">Export template</th>
          <th i18n="@@exports.periodContaining">Period containing</th>
          <th i18n="@@exports.createdAt">Created</th>
          <th i18n="@@exports.items">Rows</th>
          <th></th>
        </tr>
      </thead>
      <tbody>
        @for (x of (history.hasValue() ? history.value() : undefined) ?? []; track x.id) {
          <tr>
            <td>
              {{ x.templateName }}
              @if (x.corrects) {
                <strong i18n="@@exports.corrective">corrective</strong>
              }
            </td>
            <td>{{ x.periodContaining }}</td>
            <td>{{ x.createdAt }}</td>
            <td>{{ x.items }}</td>
            <td><p-button icon="pi pi-download" [text]="true" (onClick)="file(x)" data-test="export-file" /></td>
          </tr>
        }
      </tbody>
    </table>
  `,
})
export class PayrollExports {
  private readonly api = inject(ReportsService);
  private readonly organization = inject(OrganizationApi);
  readonly measures = MEASURES;
  readonly sources = Object.values(ExportSource);
  readonly measureText = measureText;
  readonly blockText = (r: string) => blockTexts[r]?.() ?? r;
  readonly editing = signal<ExportTemplate | null>(null);
  readonly name = signal('');
  readonly definition = signal<ExportDefinition>(emptyDefinition());
  readonly blocked = signal<BlockedItem[]>([]);
  readonly error = signal<string | null>(null);
  private readonly today = new Date().toISOString().slice(0, 10);

  readonly templates = rxResource({ stream: () => this.api.listExportTemplates().pipe(map((t) => t.items)) });
  readonly history = rxResource({ stream: () => this.api.listExports({}).pipe(map((e) => e.items)) });
  private readonly departments = rxResource({ stream: () => this.organization.listDepartments() });
  readonly nodes = computed(() =>
    tree((this.departments.hasValue() ? this.departments.value() : undefined) ?? [], this.today),
  );

  sourceText(s: string): string {
    return sourceTexts[s]?.() ?? s;
  }

  pick(id: string): void {
    const t = ((this.templates.hasValue() ? this.templates.value() : undefined) ?? []).find((x) => x.id === id) ?? null;
    this.editing.set(t);
    this.name.set(t?.name ?? '');
    this.definition.set(t ? structuredClone(t.definition) : emptyDefinition());
  }

  patch(change: Partial<ExportDefinition>): void {
    this.definition.set({ ...this.definition(), ...change });
  }

  column(i: number, change: Partial<ExportColumn>): void {
    this.patch({ columns: this.definition().columns.map((c, j) => (j === i ? { ...c, ...change } : c)) });
  }

  addColumn(): void {
    this.patch({
      columns: [...this.definition().columns, { source: ExportSource.Measure, measure: 'worked', code: '' }],
    });
  }

  removeColumn(i: number): void {
    this.patch({ columns: this.definition().columns.filter((_, j) => j !== i) });
  }

  saveTemplate(): Promise<void> {
    const exportTemplateInput = { name: this.name(), definition: this.definition() };
    const current = this.editing();
    return this.guard(async () => {
      const saved = current
        ? await firstValueFrom(this.api.updateExportTemplate({ id: current.id, exportTemplateInput }))
        : await firstValueFrom(this.api.createExportTemplate({ exportTemplateInput }));
      this.editing.set(saved);
      this.templates.reload();
    });
  }

  run(event: Event): Promise<void> {
    event.preventDefault();
    const data = new FormData(event.target as HTMLFormElement);
    const department = String(data.get('department'));
    return this.guard(async () => {
      this.blocked.set([]);
      try {
        await firstValueFrom(
          this.api.runExport({
            exportInput: {
              templateId: String(data.get('template')),
              periodContaining: String(data.get('day')),
              filters: department
                ? { departments: [{ id: department, subtree: true }], personIds: [], employmentIds: [] }
                : undefined,
            },
          }),
        );
        this.history.reload();
      } catch (e) {
        this.blocked.set(blockedOf(e));
        if (this.blocked().length === 0) {
          throw e;
        }
      }
    });
  }

  file(x: Export): Promise<void> {
    return this.guard(async () => {
      const blob = await firstValueFrom(this.api.exportFile({ id: x.id }));
      download(blob, `${x.templateName}-${x.periodContaining}.${blob.type.includes('xml') ? 'xml' : 'csv'}`);
    });
  }

  private async guard(action: () => Promise<void>): Promise<void> {
    this.error.set(null);
    try {
      await action();
    } catch (e) {
      this.error.set(e instanceof ApiProblem ? e.message : String(e));
    }
  }
}

const sourceTexts: Record<string, () => string> = {
  measure: () => $localize`:@@exports.sourceMeasure:measure`,
  bank_balance: () => $localize`:@@exports.sourceBankBalance:time bank balance`,
  bank_payout: () => $localize`:@@exports.sourceBankPayout:time bank payout`,
  employee_number: () => $localize`:@@exports.sourceEmployeeNumber:employee number`,
  last_name: () => $localize`:@@exports.sourceLastName:last name`,
  first_name: () => $localize`:@@exports.sourceFirstName:first name`,
  period_from: () => $localize`:@@exports.sourcePeriodFrom:period from`,
  period_to: () => $localize`:@@exports.sourcePeriodTo:period to`,
};
