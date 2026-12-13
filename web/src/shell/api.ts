// SPDX-License-Identifier: AGPL-3.0-only

// Who calls the REST API, and every call to it. Either an API token, which
// lives in this tab's sessionStorage (or only in memory when storage is
// blocked) and is sent as a bearer token, or a signed-in person's session,
// an HttpOnly cookie the browser sends and no script can read. A token wins:
// with one, the cookie is not sent.

const TOKEN_KEY = 'ngcdb:token';

let memToken = '';

export class AuthError extends Error {}

// An API error carries the status and the server's details list.
export interface APIError extends Error {
  status?: number;
  details?: string[];
}

export function token(): string {
  try {
    return sessionStorage.getItem(TOKEN_KEY) || memToken;
  } catch {
    return memToken;
  }
}

export function setToken(t: string): void {
  try {
    if (t) sessionStorage.setItem(TOKEN_KEY, t);
    else sessionStorage.removeItem(TOKEN_KEY);
  } catch {
    /* storage blocked: the token lives only as long as this page */
  }
  memToken = t;
}

// session says whether calls without a token use the session cookie.
let session = false;

export function usesSession(): boolean {
  return session && !token();
}

export function setSession(on: boolean): void {
  session = on;
}

// SignInConfig is what GET /auth/config says: whether people can sign in
// here, and the provider's name for the button, if the server knows one.
export interface SignInConfig {
  sign_in: boolean;
  provider?: string;
}

export const NO_SIGN_IN: SignInConfig = { sign_in: false };

// signInConfig never fails: an older server, or one that can't be reached,
// offers no sign-in, which leaves the token form.
export async function signInConfig(): Promise<SignInConfig> {
  try {
    const res = await fetch('/auth/config', { cache: 'no-store', credentials: 'omit' });
    if (!res.ok) return NO_SIGN_IN;
    const c = (await res.json()) as SignInConfig;
    return c?.sign_in === true ? c : NO_SIGN_IN;
  } catch {
    return NO_SIGN_IN;
  }
}

// signInURL starts a sign-in that comes back to the page at hash.
export function signInURL(hash: string): string {
  return '/auth/login?next=' + encodeURIComponent('/' + hash);
}

// endSession signs the person out on the server. It throws if that failed:
// the cookie would still be good.
export async function endSession(): Promise<void> {
  let res: Response;
  try {
    res = await fetch('/auth/logout', { method: 'POST', cache: 'no-store', credentials: 'same-origin' });
  } catch (e) {
    throw new Error('Cannot reach the server (' + (e as Error).message + ').');
  }
  if (!res.ok) throw new Error('The server answered ' + res.status + '.');
}

// api calls /api/v1<path>. opts.method defaults to GET; opts.body is sent as
// JSON. It returns the decoded body, or null for 204 No Content, and throws
// AuthError when the token or session is missing or rejected.
export async function api<T>(path: string, opts: { method?: string; body?: unknown } = {}): Promise<T> {
  const tok = token();
  const person = usesSession();
  if (!tok && !person) throw new AuthError('no token');
  const method = opts.method || 'GET';
  const headers: Record<string, string> = { Accept: 'application/json' };
  if (tok) headers.Authorization = 'Bearer ' + tok;
  if (opts.body !== undefined) headers['Content-Type'] = 'application/json';
  let res: Response;
  try {
    res = await fetch('/api/v1' + path, {
      method,
      headers,
      body: opts.body === undefined ? undefined : JSON.stringify(opts.body),
      cache: 'no-store',
      credentials: person ? 'same-origin' : 'omit',
    });
  } catch (e) {
    throw new Error('Cannot reach the server (' + (e as Error).message + ').');
  }
  if (res.status === 401) throw new AuthError(person ? 'Your session has ended. Sign in again.' : 'The token was rejected.');
  if (res.status === 204) return null as T;
  let body: { error?: string; details?: string[] } | null = null;
  try {
    body = await res.json();
  } catch {
    /* not JSON */
  }
  if (!res.ok) {
    let msg = body?.error || res.statusText || 'request failed';
    if (res.status === 403 && body?.error === 'token lacks the "write" scope') {
      msg = person ? 'your role only allows reading. Ask an administrator for the editor role'
        : 'this token has no "write" scope, so it can only read. Sign in with a write token to make changes';
    }
    const err: APIError = new Error(res.status + ': ' + msg);
    err.status = res.status;
    err.details = body?.details;
    throw err;
  }
  return body as T;
}
