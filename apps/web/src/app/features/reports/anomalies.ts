import { ChangeDetectionStrategy, Component, inject, signal } from '@angular/core';
import { rxResource } from '@angular/core/rxjs-interop';
import { map } from 'rxjs';

import { DefaultService as AttendanceApi } from '../../../api/attendance';

@Component({
  selector: 'cw-anomalies',
  changeDetection: ChangeDetectionStrategy.OnPush,
  styles: `
    .row {
      display: flex;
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
  `,
  template: `
    <p i18n="@@anomalies.help">Attendance events of one person sent by more than one device at the same time.</p>
    <div class="row">
      <input type="date" [value]="from()" (change)="from.set($any($event.target).value)" data-test="anomalies-from" />
      <input type="date" [value]="to()" (change)="to.set($any($event.target).value)" data-test="anomalies-to" />
    </div>
    <table data-test="anomalies">
      <thead>
        <tr>
          <th i18n="@@department.person">Person</th>
          <th i18n="@@anomalies.at">Time</th>
          <th i18n="@@anomalies.device">Device</th>
        </tr>
      </thead>
      <tbody>
        @for (a of (anomalies.hasValue() ? anomalies.value() : undefined) ?? []; track a.eventId) {
          <tr>
            <td>{{ a.lastName }} {{ a.firstName }}</td>
            <td>{{ a.at }}</td>
            <td>{{ a.deviceId ?? '—' }}</td>
          </tr>
        } @empty {
          <tr>
            <td colspan="3" i18n="@@anomalies.none">No anomalies in this range.</td>
          </tr>
        }
      </tbody>
    </table>
  `,
})
export class Anomalies {
  private readonly api = inject(AttendanceApi);
  private readonly today = new Date().toISOString().slice(0, 10);
  readonly from = signal(`${this.today.slice(0, 7)}-01`);
  readonly to = signal(this.today);
  readonly anomalies = rxResource({
    params: () => ({ from: this.from(), to: this.to() }),
    stream: ({ params }) => this.api.listAnomalies({ ...params, limit: 500 }).pipe(map((a) => a.items)),
  });
}
