// Stands in for @vcfa/container-hooks, which only the portal has: the tokens page.ts provides.
import { InjectionToken } from '@angular/core';

export const AuthTokenHolderService = new InjectionToken<{ jwt: string }>('session');
export const SESSION_ORGANIZATION = new InjectionToken<string>('organization');
