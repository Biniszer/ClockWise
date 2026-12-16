import { Directive, TemplateRef, ViewContainerRef, computed, effect, inject, input } from '@angular/core';
import { CanActivateFn, Router } from '@angular/router';

import { SessionStore } from './session.store';

export function hasAny(granted: readonly string[], wanted: readonly string[]): boolean {
  return wanted.length === 0 || wanted.some((p) => granted.includes(p));
}

export function requirePermission(...wanted: string[]): CanActivateFn {
  return () => {
    const session = inject(SessionStore);
    return hasAny(session.person()?.permissions ?? [], wanted) || inject(Router).parseUrl('/');
  };
}

@Directive({ selector: '[cwCan]' })
export class Can {
  private readonly session = inject(SessionStore);
  private readonly template = inject(TemplateRef<unknown>);
  private readonly view = inject(ViewContainerRef);
  readonly cwCan = input.required<readonly string[]>();
  private readonly allowed = computed(() => hasAny(this.session.person()?.permissions ?? [], this.cwCan()));

  constructor() {
    effect(() => {
      this.view.clear();
      if (this.allowed()) {
        this.view.createEmbeddedView(this.template);
      }
    });
  }
}
