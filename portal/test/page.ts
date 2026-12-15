// The plugin's page on its own, for page.test.mjs: the portal's part is made up (hooks.ts).
import '@angular/compiler';
import { bootstrapApplication } from '@angular/platform-browser';
import { AuthTokenHolderService, SESSION_ORGANIZATION } from '@vcfa/container-hooks';
import 'zone.js';
import { HomeComponent } from '../src/app/home.component';

const jwt = `x.${btoa(JSON.stringify({ preferred_username: 'sample' }))}.x`;
void bootstrapApplication(HomeComponent, {
  providers: [
    { provide: AuthTokenHolderService, useValue: { jwt } },
    { provide: SESSION_ORGANIZATION, useValue: 'example' },
  ],
});
