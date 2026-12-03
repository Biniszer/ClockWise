import { bootstrapApplication } from '@angular/platform-browser';
import { appConfig } from './app/app.config';
import { App } from './app/app';

fetch('/primeui.json')
  .then((r) => r.json() as Promise<{ license?: string }>)
  .catch(() => ({ license: undefined }))
  .then(({ license }) => bootstrapApplication(App, appConfig(license)))
  .catch((err) => console.error(err));
