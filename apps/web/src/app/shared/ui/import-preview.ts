import { ChangeDetectionStrategy, Component, computed, input, signal } from '@angular/core';

export interface ImportRow {
  row: number;
  employeeNumber: string;
  action: string;
  changes: string[];
  errors: { field: string; code: string }[];
}

export interface ImportCountsView {
  create: number;
  update: number;
  unchanged: number;
  error: number;
}

export interface ImportPreviewView {
  rows: ImportRow[];
  counts: ImportCountsView;
}

const actionTexts: Record<string, () => string> = {
  create: () => $localize`:@@import.action.create:new`,
  update: () => $localize`:@@import.action.update:changed`,
  unchanged: () => $localize`:@@import.action.unchanged:unchanged`,
  error: () => $localize`:@@import.action.error:error`,
};

const codeTexts: Record<string, () => string> = {
  required: () => $localize`:@@import.code.required:required`,
  invalid: () => $localize`:@@import.code.invalid:invalid value`,
  unknown_department: () => $localize`:@@import.code.unknownDepartment:unknown department`,
  unknown_person: () => $localize`:@@import.code.unknownPerson:unknown employee number`,
  unknown_employment: () => $localize`:@@import.code.unknownEmployment:no employment starting on this date`,
  duplicate_row: () => $localize`:@@import.code.duplicate:repeated row`,
  login_taken: () => $localize`:@@import.code.loginTaken:login already used`,
  login_immutable: () => $localize`:@@import.code.loginImmutable:the account exists with another login`,
  employee_number_taken: () => $localize`:@@import.code.numberTaken:employee number already used`,
  forbidden: () => $localize`:@@import.code.forbidden:outside your scope`,
  department_not_started: () => $localize`:@@import.code.departmentNotStarted:department does not exist on this date`,
  date_outside_lifetime: () => $localize`:@@import.code.outsideLifetime:date outside the employment`,
};

export function actionText(action: string): string {
  return actionTexts[action]?.() ?? action;
}

export function codeText(code: string): string {
  return codeTexts[code]?.() ?? code;
}

@Component({
  selector: 'cw-import-preview',
  changeDetection: ChangeDetectionStrategy.OnPush,
  styles: `
    :host {
      display: block;
      padding: 1rem;
    }
    .people {
      display: grid;
      grid-template-columns: 16rem 1fr;
      gap: 1rem;
    }
    .controls,
    form,
    .actions,
    .links,
    .counts {
      display: flex;
      flex-wrap: wrap;
      gap: 0.75rem;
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
    .tag {
      margin-right: 0.5rem;
    }
    .error,
    tr.error {
      color: var(--p-red-700, #b91c1c);
    }
  `,
  template: `
    <p class="counts" data-test="counts">
      <span i18n="@@import.counts.create">New: {{ preview().counts.create }}</span>
      <span i18n="@@import.counts.update">Changed: {{ preview().counts.update }}</span>
      <span i18n="@@import.counts.unchanged">Unchanged: {{ preview().counts.unchanged }}</span>
      <span class="errors" i18n="@@import.counts.error">With errors: {{ preview().counts.error }}</span>
    </p>
    <label>
      <input type="checkbox" [checked]="onlyIssues()" (change)="onlyIssues.set(!onlyIssues())" />
      <span i18n="@@import.onlyChanges">Only new, changed and wrong rows</span>
    </label>
    <table data-test="import-rows">
      <thead>
        <tr>
          <th i18n="@@import.row">Row</th>
          <th i18n="@@import.employeeNumber">Employee number</th>
          <th i18n="@@import.action">Action</th>
          <th i18n="@@import.details">Details</th>
        </tr>
      </thead>
      <tbody>
        @for (r of shown(); track r.row) {
          <tr [class]="r.action">
            <td>{{ r.row }}</td>
            <td>{{ r.employeeNumber }}</td>
            <td>{{ actionText(r.action) }}</td>
            <td>
              @for (e of r.errors; track e.field + e.code) {
                <span class="tag error">{{ e.field }}: {{ codeText(e.code) }}</span>
              }
              @if (r.changes.length > 0) {
                {{ r.changes.join(', ') }}
              }
            </td>
          </tr>
        }
      </tbody>
    </table>
  `,
})
export class ImportPreview {
  readonly preview = input.required<ImportPreviewView>();
  readonly onlyIssues = signal(true);
  readonly shown = computed(() =>
    this.onlyIssues() ? this.preview().rows.filter((r) => r.action !== 'unchanged') : this.preview().rows,
  );
  readonly actionText = actionText;
  readonly codeText = codeText;
}
