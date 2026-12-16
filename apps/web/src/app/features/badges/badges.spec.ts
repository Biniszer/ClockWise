import { HttpHeaders, HttpResponse } from '@angular/common/http';
import { TestBed } from '@angular/core/testing';
import { ActivatedRoute, convertToParamMap } from '@angular/router';
import { of, throwError } from 'rxjs';

import { DefaultService as AttendanceApi } from '../../../api/attendance';
import { Device, DeviceStatusEnum, DefaultService as OrganizationApi, Person } from '../../../api/organization';
import { SessionStore } from '../../core/session.store';
import { Badges, silent } from './badges';

const now = new Date('2026-12-16T12:00:00Z');
const device = (status: DeviceStatusEnum): Device => ({ id: 'd1', name: 'Kiosk', status, version: 1 });

describe('silent', () => {
  it('warns about active devices past the threshold or never seen', () => {
    const active = device(DeviceStatusEnum.Active);
    expect(silent(active, { deviceId: 'd1', lastContactAt: '2026-12-15T11:00:00Z' }, 24, now)).toBe(true);
    expect(silent(active, { deviceId: 'd1', lastContactAt: '2026-12-15T13:00:00Z' }, 24, now)).toBe(false);
    expect(silent(active, undefined, 24, now)).toBe(true);
    expect(silent(device(DeviceStatusEnum.Pending), undefined, 24, now)).toBe(false);
    expect(silent(device(DeviceStatusEnum.Blocked), undefined, 24, now)).toBe(false);
  });
});

describe('Badges', () => {
  it('prints chosen people, reports the skipped ones and flags silent devices', async () => {
    const pdf = new HttpResponse({ body: new Blob(['%PDF']), headers: new HttpHeaders({ 'X-Badges-Skipped': '1' }) });
    const printBadges = vi.fn(() => of(pdf));
    const listDeviceContacts = vi.fn(() =>
      of({ silenceHours: 24, items: [{ deviceId: 'd1', lastContactAt: '2020-01-01T00:00:00Z' }] }),
    );
    URL.createObjectURL = vi.fn(() => 'blob:x');
    URL.revokeObjectURL = vi.fn();
    TestBed.configureTestingModule({
      providers: [
        { provide: SessionStore, useValue: { person: () => ({ permissions: ['badge.manage', 'device.manage'] }) } },
        { provide: ActivatedRoute, useValue: { queryParamMap: of(convertToParamMap({})) } },
        {
          provide: OrganizationApi,
          useValue: {
            listPersons: () => of({ items: [] }),
            listBadgeKeys: () => of({ items: [{ id: 'k1', status: 'retired', validBadges: 4 }] }),
            listDepartments: () => of([]),
            listDevices: () => of({ items: [device(DeviceStatusEnum.Active)] }),
            printBadges,
          },
        },
        { provide: AttendanceApi, useValue: { listDeviceContacts } },
      ],
    });
    const fixture = TestBed.createComponent(Badges);
    const page = fixture.componentInstance;
    for (const id of ['p1', 'p2', 'p3']) {
      page.choose({ id } as Person);
    }
    await fixture.whenStable();
    await page.print();
    fixture.detectChanges();
    expect(printBadges).toHaveBeenCalledWith(
      { badgePrint: { personIds: ['p1', 'p2', 'p3'], layout: 'a4' } },
      'response',
    );
    expect(page.notice()).toContain('1');
    expect(listDeviceContacts).toHaveBeenCalledWith({ id: ['d1'] });
    const html = fixture.nativeElement as HTMLElement;
    expect(html.querySelector('[data-test="silent"]')).not.toBeNull();
  });
});

describe('Badges with a failing API', () => {
  it('renders without throwing when a list cannot be loaded', async () => {
    TestBed.configureTestingModule({
      providers: [
        { provide: SessionStore, useValue: { person: () => ({ permissions: ['badge.manage', 'device.manage'] }) } },
        { provide: ActivatedRoute, useValue: { queryParamMap: of(convertToParamMap({})) } },
        {
          provide: OrganizationApi,
          useValue: {
            listPersons: () => of({ items: [] }),
            listBadgeKeys: () => throwError(() => new Error('down')),
            listDepartments: () => throwError(() => new Error('down')),
            listDevices: () => throwError(() => new Error('down')),
          },
        },
        { provide: AttendanceApi, useValue: { listDeviceContacts: () => of({ silenceHours: 24, items: [] }) } },
      ],
    });
    const fixture = TestBed.createComponent(Badges);
    await fixture.whenStable();
    expect(() => fixture.detectChanges()).not.toThrow();
  });
});
