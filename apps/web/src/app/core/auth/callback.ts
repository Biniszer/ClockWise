import { ChangeDetectionStrategy, Component } from '@angular/core';
import { ProgressSpinnerModule } from 'primeng/progressspinner';

@Component({
  selector: 'cw-callback',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ProgressSpinnerModule],
  template: `<main class="callback">
    <p-progress-spinner ariaLabel="Signing in" i18n-ariaLabel="@@callback.signingIn" />
  </main>`,
  styles: `
    .callback {
      display: grid;
      place-items: center;
      padding: 4rem;
    }
  `,
})
export class Callback {}
