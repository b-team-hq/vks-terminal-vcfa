// The plugin's page on its own, for page.test.mjs: the portal's part is made up (hooks.ts).
import '@angular/compiler';
import { bootstrapApplication } from '@angular/platform-browser';
import { AuthTokenHolderService, SESSION_ORGANIZATION } from '@vcfa/container-hooks';
import 'zone.js';
import { HomeComponent } from '../src/app/home.component';

const holder = { jwt: `x.${btoa(JSON.stringify({ preferred_username: 'sample' }))}.x` };
// A test renews the portal session by changing it here.
(window as unknown as { vksTestSession: typeof holder }).vksTestSession = holder;
void bootstrapApplication(HomeComponent, {
  providers: [
    { provide: AuthTokenHolderService, useValue: holder },
    { provide: SESSION_ORGANIZATION, useValue: 'example' },
  ],
});
