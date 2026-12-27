import { HttpErrorResponse, HttpInterceptorFn } from '@angular/common/http';
import { catchError, from, switchMap, throwError } from 'rxjs';

export class ApiProblem extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    readonly traceId: string | undefined,
    message: string,
    readonly body?: unknown,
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
  account_blocked: () => $localize`:@@problem.accountBlocked:Your account is blocked. Contact HR.`,
  account_not_ready: () => $localize`:@@problem.accountNotReady:The account is not created yet.`,
  login_taken: () => $localize`:@@problem.loginTaken:This login is already used by another person.`,
  login_immutable: () => $localize`:@@problem.loginImmutable:The login cannot change once the account exists.`,
  employee_number_taken: () => $localize`:@@problem.employeeNumberTaken:This employee number is already used.`,
  version_conflict: () =>
    $localize`:@@problem.versionConflict:Someone changed this data in the meantime. Reload and try again.`,
  import_changed: () => $localize`:@@problem.importChanged:The data changed since the preview. Preview the file again.`,
  import_too_large: () => $localize`:@@problem.importTooLarge:The file is too large (at most 10 000 rows and 5 MiB).`,
  edit_past_forbidden: () => $localize`:@@problem.editPastForbidden:You cannot change past dates.`,
  escalation: () => $localize`:@@problem.escalation:You cannot grant more than you have yourself.`,
  own_assignment: () => $localize`:@@problem.ownAssignment:You cannot change your own grants.`,
  confirmation_refused: () =>
    $localize`:@@problem.confirmationRefused:The confirmation was refused. Start the operation again.`,
  request_closed: () => $localize`:@@problem.requestClosed:This request is already closed.`,
  own_request: () => $localize`:@@problem.ownRequest:Someone else has to decide about this request.`,
  administrator_email_missing: () =>
    $localize`:@@problem.administratorEmail:An administrator needs an address for notifications. Set it on the card of the person first.`,
  own_account: () => $localize`:@@problem.ownAccount:You cannot reset your own login.`,
  idp_unavailable: () => $localize`:@@problem.idpUnavailable:The sign-in service is not available. Try again later.`,
  no_badges: () => $localize`:@@problem.noBadges:None of the selected people has a valid badge.`,
  too_many_badges: () => $localize`:@@problem.tooManyBadges:At most 1000 cards at once.`,
  kp_violation: () => $localize`:@@problem.kpViolation:Some values break the Labour Code minimums. See the fields.`,
  policy_archived: () => $localize`:@@problem.policyArchived:This policy is archived.`,
  policy_in_use: () =>
    $localize`:@@problem.policyInUse:The policy is still assigned from today on. Assign another one first.`,
  assignment_before_current: () =>
    $localize`:@@problem.assignmentBeforeCurrent:The date is before the current assignment. Pick a later date.`,
  impact_changed: () =>
    $localize`:@@problem.impactChanged:The affected data changed since the preview. Check the warning again.`,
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
  return new ApiProblem(error.status, code, traceId, problemMessage(error.status, code, traceId), body);
}

function textOf(blob: Blob): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result));
    reader.onerror = () => reject(reader.error);
    reader.readAsText(blob);
  });
}

async function withJsonBody(error: HttpErrorResponse): Promise<HttpErrorResponse> {
  if (!(error.error instanceof Blob)) {
    return error;
  }
  try {
    const body: unknown = JSON.parse(await textOf(error.error));
    return new HttpErrorResponse({
      error: body,
      headers: error.headers,
      status: error.status,
      statusText: error.statusText,
      url: error.url ?? undefined,
    });
  } catch {
    return error;
  }
}

export const problemsInterceptor: HttpInterceptorFn = (request, next) =>
  next(request).pipe(
    catchError((error: unknown) =>
      error instanceof HttpErrorResponse
        ? from(withJsonBody(error)).pipe(switchMap((e) => throwError(() => toProblem(e))))
        : throwError(() => error),
    ),
  );
