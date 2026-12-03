import { HttpErrorResponse, HttpInterceptorFn } from '@angular/common/http';
import { catchError, throwError } from 'rxjs';

export class ApiProblem extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    readonly traceId: string | undefined,
    message: string,
  ) {
    super(message);
  }
}

const messages: Record<string, () => string> = {
  unauthenticated: () => $localize`:@@problem.unauthenticated:Your session has expired. Sign in again.`,
  forbidden: () => $localize`:@@problem.forbidden:You do not have access to this data.`,
  unknown_identity: () => $localize`:@@problem.unknownIdentity:Your account is not linked to a person. Contact HR.`,
  not_found: () => $localize`:@@problem.notFound:The data was not found.`,
  validation: () => $localize`:@@problem.validation:The request was not valid.`,
  too_many_streams: () => $localize`:@@problem.tooManyStreams:The server is busy. Live updates will resume shortly.`,
  storage_unavailable: () =>
    $localize`:@@problem.storageUnavailable:The server cannot store data right now. Try again later.`,
};

export function problemMessage(status: number, code: string, traceId?: string): string {
  if (status === 0) {
    return $localize`:@@problem.offline:No connection to the server.`;
  }
  const text = messages[code]?.() ?? $localize`:@@problem.unexpected:Something went wrong.`;
  return status >= 500 && traceId ? $localize`:@@problem.trace:${text}:text: (error ID: ${traceId}:traceId:)` : text;
}

export function toProblem(error: HttpErrorResponse): ApiProblem {
  const body: unknown = error.error;
  const field = (name: string) =>
    typeof body === 'object' && body !== null && typeof (body as Record<string, unknown>)[name] === 'string'
      ? ((body as Record<string, unknown>)[name] as string)
      : undefined;
  const code = field('code') ?? (error.status === 0 ? 'offline' : 'unexpected');
  const traceId = field('traceId');
  return new ApiProblem(error.status, code, traceId, problemMessage(error.status, code, traceId));
}

export const problemsInterceptor: HttpInterceptorFn = (request, next) =>
  next(request).pipe(
    catchError((error: unknown) => throwError(() => (error instanceof HttpErrorResponse ? toProblem(error) : error))),
  );
