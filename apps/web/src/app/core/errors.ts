import { ErrorHandler, Injectable, signal } from '@angular/core';

@Injectable({ providedIn: 'root' })
export class UnexpectedErrors implements ErrorHandler {
  readonly last = signal<string | null>(null);

  handleError(error: unknown): void {
    console.error(error);
    this.last.set(
      $localize`:@@error.unexpected:Something went wrong. Reload the page; if it happens again, contact support.`,
    );
  }
}
