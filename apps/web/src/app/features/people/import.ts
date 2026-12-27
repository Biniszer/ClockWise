import { ChangeDetectionStrategy, Component, inject, signal } from '@angular/core';
import { RouterLink } from '@angular/router';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { Observable, catchError, firstValueFrom, map, of, switchMap } from 'rxjs';

import { DefaultService as AbsencesApi } from '../../../api/absences';
import { DefaultService as OrganizationApi, ImportResult } from '../../../api/organization';
import { ApiProblem } from '../../core/problems';
import { ImportPreview, ImportPreviewView } from '../../shared/ui/import-preview';

export interface ImportResultView {
  created: number;
  updated: number;
  unchanged: number;
  accountsRequested?: number;
  accountsError?: string;
}

export type Step = 'preview' | 'saved';

export function isPreview(body: unknown): body is ImportPreviewView {
  return typeof body === 'object' && body !== null && 'rows' in body && 'counts' in body;
}

export function requestAccounts(
  organization: Pick<OrganizationApi, 'requestAccounts'>,
  saved: ImportResult,
): Observable<ImportResultView> {
  if (saved.accounts.length === 0) {
    return of(saved);
  }
  return organization.requestAccounts({ accountsRequest: { accounts: saved.accounts } }).pipe(
    map(({ requested }) => ({ ...saved, accountsRequested: requested })),
    catchError((e: unknown) => of({ ...saved, accountsError: e instanceof ApiProblem ? e.message : String(e) })),
  );
}

export class ImportStep {
  readonly file = signal<File | null>(null);
  readonly preview = signal<ImportPreviewView | null>(null);
  readonly result = signal<ImportResultView | null>(null);
  readonly error = signal<string | null>(null);
  readonly busy = signal(false);

  constructor(private readonly send: (file: File, acknowledged?: string) => Observable<unknown>) {}

  choose(file: File | null): void {
    this.file.set(file);
    this.preview.set(null);
    this.result.set(null);
    this.error.set(null);
  }

  async check(): Promise<void> {
    await this.run(undefined);
  }

  async save(): Promise<void> {
    const preview = this.preview();
    if (preview && preview.counts.error === 0) {
      await this.run(JSON.stringify(preview.counts));
    }
  }

  private async run(acknowledged: string | undefined): Promise<void> {
    const file = this.file();
    if (!file) {
      return;
    }
    this.busy.set(true);
    this.error.set(null);
    try {
      const out = await firstValueFrom(this.send(file, acknowledged));
      if (acknowledged === undefined && isPreview(out)) {
        this.preview.set(out);
      } else {
        this.result.set(out as ImportResultView);
        this.preview.set(null);
      }
    } catch (e) {
      if (e instanceof ApiProblem && e.status === 422 && isPreview(e.body)) {
        this.preview.set(e.body);
      } else {
        this.error.set(e instanceof ApiProblem ? e.message : String(e));
        if (e instanceof ApiProblem && e.code === 'import_changed') {
          this.preview.set(null);
        }
      }
    } finally {
      this.busy.set(false);
    }
  }
}

@Component({
  selector: 'cw-people-import',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, ImportPreview, MessageModule, RouterLink],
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
    <section class="import">
      <a routerLink="/people" i18n="@@people.back">← People</a>
      <h1 i18n="@@import.title">Import people and employments</h1>
      <p i18n="@@import.personsHelp">
        CSV (UTF-8, comma or semicolon) or XLSX with columns employeeNumber, firstName, lastName, login, email,
        department (path below the root, e.g. Production/Line 1, or id), from, to, fte (1/1, 1/2 or 0.5).
      </p>
      <input type="file" accept=".csv,.xlsx" data-test="persons-file" (change)="persons.choose(fileOf($event))" />
      <label>
        <input type="checkbox" [checked]="createAccounts()" (change)="createAccounts.set(!createAccounts())" />
        <span i18n="@@import.createAccounts">Create accounts for rows with a login</span>
      </label>
      <p-button
        label="Preview"
        [disabled]="!persons.file() || persons.busy()"
        data-test="persons-check"
        (onClick)="persons.check()"
        i18n-label="@@import.preview"
      />
      @if (persons.error(); as e) {
        <p-message severity="error">{{ e }}</p-message>
      }
      @if (persons.preview(); as p) {
        <cw-import-preview [preview]="p" />
        <p-button
          label="Save"
          [disabled]="p.counts.error > 0 || persons.busy()"
          data-test="persons-save"
          (onClick)="persons.save()"
          i18n-label="@@import.save"
        />
      }
      @if (persons.result(); as r) {
        <p-message severity="success" data-test="persons-result" i18n="@@import.personsSaved"
          >Saved: {{ r.created }} new, {{ r.updated }} changed, {{ r.unchanged }} unchanged; accounts requested:
          {{ r.accountsRequested ?? 0 }}.</p-message
        >
        @if (r.accountsError; as message) {
          <p-message severity="error" data-test="accounts-error" i18n="@@import.accountsFailed"
            >The people are saved, but their accounts were not requested: {{ message }} Import the same file again to
            retry.</p-message
          >
        }
      }

      <h2 i18n="@@import.poolTitle">Leave pools</h2>
      <p i18n="@@import.poolHelp">
        Columns employeeNumber, employmentFrom (start date of the employment), year, days (after proportions for part
        time and part of the year); optional opening balance carriedOver and usedOutside (like 10d 4h) and
        onDemandUsedOutside (days).
      </p>
      <input type="file" accept=".csv,.xlsx" data-test="pools-file" (change)="pools.choose(fileOf($event))" />
      <p-button
        label="Preview"
        [disabled]="!pools.file() || pools.busy()"
        data-test="pools-check"
        (onClick)="pools.check()"
        i18n-label="@@import.preview"
      />
      @if (pools.error(); as e) {
        <p-message severity="error">{{ e }}</p-message>
      }
      @if (pools.preview(); as p) {
        <cw-import-preview [preview]="p" />
        <p-button
          label="Save"
          [disabled]="p.counts.error > 0 || pools.busy()"
          data-test="pools-save"
          (onClick)="pools.save()"
          i18n-label="@@import.save"
        />
      }
      @if (pools.result(); as r) {
        <p-message severity="success" data-test="pools-result" i18n="@@import.poolsSaved"
          >Saved: {{ r.created }} new, {{ r.updated }} changed, {{ r.unchanged }} unchanged.</p-message
        >
      }
    </section>
  `,
})
export class PeopleImport {
  private readonly organization = inject(OrganizationApi);
  private readonly absences = inject(AbsencesApi);
  readonly createAccounts = signal(false);
  readonly persons = new ImportStep((file, acknowledgedCounts) =>
    this.organization
      .importPersons({
        file,
        dryRun: acknowledgedCounts === undefined,
        createAccounts: this.createAccounts(),
        acknowledgedCounts,
      })
      .pipe(
        switchMap((out): Observable<unknown> =>
          'accounts' in out ? requestAccounts(this.organization, out) : of(out),
        ),
      ),
  );
  readonly pools = new ImportStep((file, acknowledgedCounts) =>
    this.absences.importEntitlements({ file, dryRun: acknowledgedCounts === undefined, acknowledgedCounts }),
  );

  fileOf(event: Event): File | null {
    return (event.target as HTMLInputElement).files?.[0] ?? null;
  }
}
