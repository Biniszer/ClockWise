import { ChangeDetectionStrategy, Component, computed, inject, signal } from '@angular/core';

import { hasAny } from '../../core/permissions';
import { SessionStore } from '../../core/session.store';
import { Anomalies } from './anomalies';
import { PayrollExports } from './exports';
import { ReportOrders } from './orders';
import { ReportTemplates } from './templates';

type Tab = 'orders' | 'templates' | 'exports' | 'anomalies';

@Component({
  selector: 'cw-reports',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [Anomalies, PayrollExports, ReportOrders, ReportTemplates],
  styles: `
    :host {
      display: block;
      padding: 1rem;
    }
    nav {
      display: flex;
      gap: 0.5rem;
      margin-bottom: 1rem;
    }
    nav button {
      background: none;
      border: none;
      border-bottom: 2px solid transparent;
      padding: 0.25rem 0.5rem;
      cursor: pointer;
    }
    nav button.active {
      border-bottom-color: var(--p-primary-color, #4f46e5);
      font-weight: 600;
    }
  `,
  template: `
    <h1 i18n="@@reports.title">Reports</h1>
    <nav>
      @if (canRun()) {
        <button
          type="button"
          [class.active]="tab() === 'orders'"
          (click)="tab.set('orders')"
          data-test="tab-orders"
          i18n="@@reports.tabOrders"
        >
          Reports
        </button>
        <button
          type="button"
          [class.active]="tab() === 'templates'"
          (click)="tab.set('templates')"
          data-test="tab-templates"
          i18n="@@reports.tabTemplates"
        >
          Templates
        </button>
      }
      @if (canExport()) {
        <button
          type="button"
          [class.active]="tab() === 'exports'"
          (click)="tab.set('exports')"
          data-test="tab-exports"
          i18n="@@reports.tabExports"
        >
          Payroll export
        </button>
      }
      @if (canRun()) {
        <button
          type="button"
          [class.active]="tab() === 'anomalies'"
          (click)="tab.set('anomalies')"
          data-test="tab-anomalies"
          i18n="@@reports.tabAnomalies"
        >
          Attendance anomalies
        </button>
      }
    </nav>
    @switch (tab()) {
      @case ('orders') {
        <cw-report-orders />
      }
      @case ('templates') {
        <cw-report-templates />
      }
      @case ('exports') {
        <cw-payroll-exports />
      }
      @case ('anomalies') {
        <cw-anomalies />
      }
    }
  `,
})
export class Reports {
  private readonly session = inject(SessionStore);
  private readonly permissions = computed(() => this.session.person()?.permissions ?? []);
  readonly canRun = computed(() => hasAny(this.permissions(), ['report.run']));
  readonly canExport = computed(() => hasAny(this.permissions(), ['export.run']));
  readonly tab = signal<Tab>(this.canRun() ? 'orders' : 'exports');
}
