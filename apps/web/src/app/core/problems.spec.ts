import { HttpClient, provideHttpClient, withInterceptors } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { TestBed } from '@angular/core/testing';
import { OidcSecurityService } from 'angular-auth-oidc-client';
import { firstValueFrom, of } from 'rxjs';

import { authorizationInterceptor } from './auth/authorization';
import { ApiProblem, problemsInterceptor } from './problems';

describe('WB-06 interceptors', () => {
  let http: HttpClient;
  let backend: HttpTestingController;

  beforeEach(() => {
    TestBed.configureTestingModule({
      providers: [
        provideHttpClient(withInterceptors([authorizationInterceptor, problemsInterceptor])),
        provideHttpClientTesting(),
        { provide: OidcSecurityService, useValue: { getAccessToken: () => of('token-1') } },
      ],
    });
    http = TestBed.inject(HttpClient);
    backend = TestBed.inject(HttpTestingController);
  });

  afterEach(() => backend.verify());

  it('turns problem+json into a translated message', async () => {
    const result = firstValueFrom(http.get('/worktime/v1/persons/p/calculation'));
    backend
      .expectOne('/worktime/v1/persons/p/calculation')
      .flush({ code: 'forbidden', status: 403 }, { status: 403, statusText: 'Forbidden' });
    const error = await result.catch((e: unknown) => e);
    expect(error).toBeInstanceOf(ApiProblem);
    expect((error as ApiProblem).code).toBe('forbidden');
    expect((error as ApiProblem).message).toBe('You do not have access to this data.');
  });

  it('reads problems of blob responses', async () => {
    const result = firstValueFrom(http.post('/organization/v1/badges/print', {}, { responseType: 'blob' }));
    backend
      .expectOne('/organization/v1/badges/print')
      .flush(new Blob([JSON.stringify({ code: 'no_badges', status: 422 })], { type: 'application/problem+json' }), {
        status: 422,
        statusText: 'Unprocessable Entity',
      });
    const error = await result.catch((e: unknown) => e);
    expect((error as ApiProblem).code).toBe('no_badges');
  });

  it('adds the trace id to server errors', async () => {
    const result = firstValueFrom(http.get('/organization/v1/me'));
    backend
      .expectOne('/organization/v1/me')
      .flush({ code: 'internal', status: 500, traceId: 'abc123' }, { status: 500, statusText: 'Error' });
    const error = (await result.catch((e: unknown) => e)) as ApiProblem;
    expect(error.message).toBe('Something went wrong. (error ID: abc123)');
  });

  it('sends the token only to the ClockWise APIs', async () => {
    const api = firstValueFrom(http.get('/organization/v1/me'));
    const config = firstValueFrom(http.get('/oidc.json'));
    const external = firstValueFrom(http.get('http://localhost:8081/.well-known/openid-configuration'));
    const toApi = backend.expectOne('/organization/v1/me');
    const toConfig = backend.expectOne('/oidc.json');
    const toIdp = backend.expectOne('http://localhost:8081/.well-known/openid-configuration');
    expect(toApi.request.headers.get('Authorization')).toBe('Bearer token-1');
    expect(toConfig.request.headers.has('Authorization')).toBe(false);
    expect(toIdp.request.headers.has('Authorization')).toBe(false);
    toApi.flush({});
    toConfig.flush({});
    toIdp.flush({});
    await Promise.all([api, config, external]);
  });

  it('sends the token to every service the web calls', async () => {
    for (const service of ['organization', 'attendance', 'worktime', 'absences', 'schedules', 'reports']) {
      const call = firstValueFrom(http.get(`/${service}/v1/x`));
      const request = backend.expectOne(`/${service}/v1/x`);
      expect(request.request.headers.get('Authorization')).toBe('Bearer token-1');
      request.flush({});
      await call;
    }
  });
});
