import { ChangeDetectionStrategy, Component, computed, inject, signal } from '@angular/core';
import { rxResource } from '@angular/core/rxjs-interop';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { first, firstValueFrom, map, of, switchMap, timer } from 'rxjs';

import { MEASURES } from '../../../api/measures';
import { DefaultService as OrganizationApi, Person } from '../../../api/organization';
import {
  AttributeName,
  Column,
  ColumnKind,
  Definition,
  Grouping,
  Level,
  DefaultService as ReportsService,
  Rows,
  State,
  Template,
} from '../../../api/reports';
import { ApiProblem } from '../../core/problems';
import { SessionStore } from '../../core/session.store';
import { measureText } from '../../shared/format';
import { tree } from '../../shared/tree';
import { Block, ExpressionBuilder, parse, serialize } from './expression';
import { cellText } from './orders';

export interface DraftColumn {
  label: string;
  kind: ColumnKind;
  measure: string;
  attribute: AttributeName;
  blocks: Block[];
}

export interface Draft {
  id: string | null;
  name: string;
  shared: boolean;
  level: Level;
  grouping: Grouping;
  columns: DraftColumn[];
  departments: string[];
}

export function emptyDraft(): Draft {
  return {
    id: null,
    name: '',
    shared: false,
    level: Level.Period,
    grouping: Grouping.Employment,
    columns: [newColumn()],
    departments: [],
  };
}

export function newColumn(): DraftColumn {
  return { label: '', kind: ColumnKind.Measure, measure: 'worked', attribute: AttributeName.LastName, blocks: [] };
}

export function toDefinition(d: Draft): Definition {
  return {
    level: d.level,
    grouping: d.grouping,
    filters: { departments: d.departments.map((id) => ({ id, subtree: true })), personIds: [], employmentIds: [] },
    columns: d.columns.map((c, i): Column => {
      const base = { id: `c${i + 1}`, label: c.label || `c${i + 1}`, kind: c.kind };
      switch (c.kind) {
        case ColumnKind.Measure:
          return { ...base, measure: c.measure };
        case ColumnKind.Attribute:
          return { ...base, attribute: c.attribute };
        default:
          return { ...base, expression: serialize(c.blocks) };
      }
    }),
  };
}

export function fromTemplate(t: Template): Draft {
  return {
    id: t.id,
    name: t.name,
    shared: t.shared,
    level: t.definition.level,
    grouping: t.definition.grouping,
    departments: t.definition.filters.departments.map((d) => d.id),
    columns: t.definition.columns.map((c) => ({
      ...newColumn(),
      label: c.label,
      kind: c.kind,
      measure: c.measure ?? 'worked',
      attribute: c.attribute ?? AttributeName.LastName,
      blocks: c.expression ? parse(c.expression) : [],
    })),
  };
}

@Component({
  selector: 'cw-report-templates',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, ExpressionBuilder, MessageModule],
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
    }
    th,
    td {
      text-align: left;
      padding: 0.25rem 0.5rem;
      border-bottom: 1px solid var(--cw-track);
    }
  `,
  template: `
    <div class="row">
      <select (change)="pick($any($event.target).value)" data-test="template-select">
        <option value="" i18n="@@templates.new">— new template —</option>
        @for (t of (templates.hasValue() ? templates.value() : undefined) ?? []; track t.id) {
          <option [value]="t.id" [selected]="t.id === draft().id">
            {{ t.name }}{{ t.shared ? ' ★' : '' }}{{ t.ownerId === me() ? '' : ' (' + sharedText + ')' }}
          </option>
        }
      </select>
      <input
        placeholder="Template name"
        i18n-placeholder="@@templates.name"
        [value]="draft().name"
        (input)="patch({ name: $any($event.target).value })"
        data-test="template-name"
      />
      <label>
        <input type="checkbox" [checked]="draft().shared" (change)="patch({ shared: !draft().shared })" />
        <span i18n="@@templates.shared">Shared</span>
      </label>
      <select [value]="draft().level" (change)="patch({ level: $any($event.target).value })">
        <option value="period" i18n="@@templates.levelPeriod">per period</option>
        <option value="day" i18n="@@templates.levelDay">per day</option>
      </select>
      <select [value]="draft().grouping" (change)="patch({ grouping: $any($event.target).value })">
        <option value="employment" i18n="@@templates.byEmployment">by employment</option>
        <option value="department" i18n="@@templates.byDepartment">by department</option>
        <option value="none" i18n="@@templates.noGrouping">no grouping</option>
      </select>
    </div>

    @for (c of draft().columns; track $index; let i = $index) {
      <fieldset [attr.data-test]="'column-' + i">
        <legend i18n="@@templates.column">Column {{ i + 1 }}</legend>
        <div class="row">
          <input
            placeholder="Header"
            i18n-placeholder="@@templates.header"
            [value]="c.label"
            (input)="column(i, { label: $any($event.target).value })"
            data-test="column-label"
          />
          <select [value]="c.kind" (change)="column(i, { kind: $any($event.target).value })" data-test="column-kind">
            <option value="measure" i18n="@@templates.kindMeasure">measure</option>
            <option value="attribute" i18n="@@templates.kindAttribute">attribute</option>
            <option value="expression" i18n="@@templates.kindExpression">calculation</option>
          </select>
          @switch (c.kind) {
            @case ('measure') {
              <select [value]="c.measure" (change)="column(i, { measure: $any($event.target).value })">
                @for (m of measures; track m) {
                  <option [value]="m">{{ measureText(m) }}</option>
                }
              </select>
            }
            @case ('attribute') {
              <select [value]="c.attribute" (change)="column(i, { attribute: $any($event.target).value })">
                @for (a of attributes; track a) {
                  <option [value]="a">{{ attributeText(a) }}</option>
                }
              </select>
            }
          }
          <p-button
            icon="pi pi-trash"
            [text]="true"
            severity="danger"
            [disabled]="draft().columns.length === 1"
            (onClick)="removeColumn(i)"
          />
        </div>
        @if (c.kind === 'expression') {
          <cw-expression [blocks]="c.blocks" (blocksChange)="column(i, { blocks: $event })" />
          @if (fieldError()?.columnId === 'c' + (i + 1)) {
            <p-message severity="error" data-test="expression-error">{{ fieldError()?.message }}</p-message>
          }
        }
      </fieldset>
    }
    <p-button
      label="Add column"
      [text]="true"
      (onClick)="addColumn()"
      data-test="add-column"
      i18n-label="@@templates.addColumn"
    />

    <fieldset>
      <legend i18n="@@templates.filters">Departments (empty: everyone in scope)</legend>
      @for (n of nodes(); track n.id) {
        <label [style.padding-left.rem]="n.depth" class="row">
          <input type="checkbox" [checked]="draft().departments.includes(n.id)" (change)="toggleDepartment(n.id)" />
          {{ n.name }}
        </label>
      }
    </fieldset>

    <fieldset>
      <legend i18n="@@templates.preview">Preview on a few people</legend>
      <div class="row">
        <input
          type="search"
          placeholder="Surname"
          i18n-placeholder="@@templates.searchPerson"
          (input)="q.set($any($event.target).value)"
          data-test="preview-search"
        />
        @for (p of (found.hasValue() ? found.value() : undefined) ?? []; track p.id) {
          <label>
            <input
              type="checkbox"
              [checked]="previewPeople().has(p.id)"
              (change)="togglePerson(p)"
              data-test="preview-person"
            />
            {{ p.lastName }} {{ p.firstName }}
          </label>
        }
      </div>
      <div class="row">
        <input type="date" #from [value]="monthStart" />
        <input type="date" #to [value]="today" />
        <p-button
          label="Preview"
          [disabled]="previewPeople().size === 0"
          (onClick)="preview(from.value, to.value)"
          data-test="preview"
          i18n-label="@@templates.runPreview"
        />
      </div>
      @if (previewRows(); as rows) {
        <table data-test="preview-rows">
          <thead>
            <tr>
              @for (c of rows.columns; track c.id) {
                <th>{{ c.label }}</th>
              }
            </tr>
          </thead>
          <tbody>
            @for (r of rows.rows; track $index) {
              <tr>
                @for (cell of r.cells; track $index) {
                  <td>{{ cellText(cell) }}</td>
                }
              </tr>
            }
          </tbody>
        </table>
      }
    </fieldset>

    @if (error(); as e) {
      <p-message severity="error" data-test="error">{{ e }}</p-message>
    }
    <div class="row">
      <p-button
        label="Save template"
        (onClick)="save()"
        [disabled]="!draft().name"
        data-test="save-template"
        i18n-label="@@templates.save"
      />
      @if (draft().id) {
        <p-button label="Delete" severity="danger" [text]="true" (onClick)="remove()" i18n-label="@@templates.delete" />
      }
    </div>
  `,
})
export class ReportTemplates {
  private readonly api = inject(ReportsService);
  private readonly organization = inject(OrganizationApi);
  private readonly session = inject(SessionStore);
  readonly measures = MEASURES;
  readonly attributes = Object.values(AttributeName);
  readonly measureText = measureText;
  readonly cellText = cellText;
  readonly sharedText = $localize`:@@templates.sharedBy:shared`;
  readonly today = new Date().toISOString().slice(0, 10);
  readonly monthStart = `${this.today.slice(0, 7)}-01`;
  readonly me = computed(() => this.session.person()?.personId);
  readonly draft = signal<Draft>(emptyDraft());
  readonly q = signal('');
  readonly previewPeople = signal(new Map<string, Person>());
  readonly previewRows = signal<Rows | null>(null);
  readonly error = signal<string | null>(null);
  readonly fieldError = signal<{ columnId: string; message: string } | null>(null);

  readonly templates = rxResource({ stream: () => this.api.listTemplates().pipe(map((t) => t.items)) });
  private readonly departments = rxResource({ stream: () => this.organization.listDepartments() });
  readonly nodes = computed(() =>
    tree((this.departments.hasValue() ? this.departments.value() : undefined) ?? [], this.today),
  );
  readonly found = rxResource({
    params: () => this.q().trim(),
    stream: ({ params }) =>
      params.length < 2 ? of([]) : this.organization.listPersons({ q: params, limit: 10 }).pipe(map((p) => p.items)),
  });

  attributeText(a: string): string {
    return attributeTexts[a]?.() ?? a;
  }

  pick(id: string): void {
    const t = ((this.templates.hasValue() ? this.templates.value() : undefined) ?? []).find((x) => x.id === id);
    this.draft.set(t ? fromTemplate(t) : emptyDraft());
    this.previewRows.set(null);
    this.fieldError.set(null);
  }

  patch(change: Partial<Draft>): void {
    this.draft.set({ ...this.draft(), ...change });
  }

  column(i: number, change: Partial<DraftColumn>): void {
    this.patch({ columns: this.draft().columns.map((c, j) => (j === i ? { ...c, ...change } : c)) });
  }

  addColumn(): void {
    this.patch({ columns: [...this.draft().columns, newColumn()] });
  }

  removeColumn(i: number): void {
    this.patch({ columns: this.draft().columns.filter((_, j) => j !== i) });
  }

  toggleDepartment(id: string): void {
    const d = this.draft().departments;
    this.patch({ departments: d.includes(id) ? d.filter((x) => x !== id) : [...d, id] });
  }

  togglePerson(p: Person): void {
    const next = new Map(this.previewPeople());
    if (!next.delete(p.id)) {
      if (next.size >= 5) {
        return;
      }
      next.set(p.id, p);
    }
    this.previewPeople.set(next);
  }

  preview(from: string, to: string): Promise<void> {
    return this.run(async () => {
      const { id } = await firstValueFrom(
        this.api.previewTemplate({
          previewInput: {
            definition: toDefinition(this.draft()),
            personIds: [...this.previewPeople().keys()],
            from,
            to,
          },
        }),
      );
      const report = await firstValueFrom(
        timer(0, 500).pipe(
          switchMap(() => this.api.getReport({ id })),
          first((r) => r.state === State.Done || r.state === State.Failed),
        ),
      );
      if (report.state === State.Failed) {
        this.error.set(report.error ?? null);
        return;
      }
      this.previewRows.set(await firstValueFrom(this.api.reportRows({ id, limit: 50 })));
    });
  }

  save(): Promise<void> {
    const d = this.draft();
    const templateInput = { name: d.name, shared: d.shared, definition: toDefinition(d) };
    return this.run(async () => {
      const saved = d.id
        ? await firstValueFrom(this.api.updateTemplate({ id: d.id, templateInput }))
        : await firstValueFrom(this.api.createTemplate({ templateInput }));
      this.templates.reload();
      this.patch({ id: saved.id });
    });
  }

  remove(): Promise<void> {
    const id = this.draft().id;
    return id
      ? this.run(async () => {
          await firstValueFrom(this.api.deleteTemplate({ id }));
          this.templates.reload();
          this.draft.set(emptyDraft());
        })
      : Promise.resolve();
  }

  private async run(action: () => Promise<void>): Promise<void> {
    this.error.set(null);
    this.fieldError.set(null);
    try {
      await action();
    } catch (e) {
      if (e instanceof ApiProblem) {
        const body = e.body as { columnId?: string } | undefined;
        if (body?.columnId) {
          this.fieldError.set({ columnId: body.columnId, message: e.message });
        }
        this.error.set(e.message);
        return;
      }
      this.error.set(String(e));
    }
  }
}

const attributeTexts: Record<string, () => string> = {
  date: () => $localize`:@@attribute.date:Date`,
  last_name: () => $localize`:@@attribute.lastName:Last name`,
  first_name: () => $localize`:@@attribute.firstName:First name`,
  employee_number: () => $localize`:@@attribute.employeeNumber:Employee number`,
  department: () => $localize`:@@attribute.department:Department`,
  fte: () => $localize`:@@attribute.fte:FTE`,
  absence: () => $localize`:@@attribute.absence:Absence`,
};
