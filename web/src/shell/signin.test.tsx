// SPDX-License-Identifier: AGPL-3.0-only

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { App } from './App';
import { clearCaches } from './data';
import { api, setSession, setToken } from './api';

const ALICE = {
  id: 'u1', name: 'alice', kind: 'user', role: 'editor', scopes: ['read', 'write'], created_at: '2026-11-25T08:00:00Z',
  expires_at: '2026-11-25T16:00:00Z', user: { id: 'u1', handle: 'alice', display_name: 'Alice Example', email: 'alice@example.com' },
};
const BOB = { ...ALICE, id: 'u2', name: 'bob', role: 'admin', scopes: ['read', 'write', 'admin'], user: { id: 'u2', handle: 'bob', display_name: 'Bob Example', email: '' } };
const TOKEN = { id: 't1', name: 'carol', kind: 'token', scopes: ['read'], created_at: '2026-11-25T08:00:00Z' };

// The server: who the cookie names (null: no session), and the sign-in
// settings (null: a server from before GET /auth/config).
let cookie: typeof ALICE | null;
let config: object | null;
let logoutStatus: number;
let calls: { path: string; init: RequestInit }[];

const json = (status: number, body: unknown) =>
  new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

const fetchMock = vi.fn(async (path: string, init: RequestInit = {}) => {
  calls.push({ path, init });
  if (path === '/auth/config') return config ? json(200, config) : json(404, {});
  if (path === '/auth/logout') {
    if (logoutStatus === 204) cookie = null;
    return json(logoutStatus, {});
  }
  const bearer = (init.headers as Record<string, string>).Authorization;
  const who = bearer ? TOKEN : init.credentials === 'same-origin' ? cookie : null;
  if (!who) return json(401, { error: 'missing bearer token' });
  if (path === '/api/v1/me') return json(200, who);
  if (init.method && init.method !== 'GET') return json(403, { error: 'token lacks the "write" scope' });
  if (path === '/api/v1/types') return json(200, []);
  return json(404, { error: 'not found' });
});
const asked = (path: string) => calls.filter((c) => c.path === path);

beforeEach(() => {
  vi.stubGlobal('fetch', fetchMock);
  clearCaches();
  setToken('');
  setSession(false);
  location.hash = '#/types';
  cookie = null;
  config = { sign_in: true, provider: 'Microsoft' };
  logoutStatus = 204;
  calls = [];
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  setToken('');
  setSession(false);
});

describe('sign-in page', () => {
  it('offers the provider first, comes back to the page asked for, and keeps the token form', async () => {
    location.hash = '#/cis?type=vm&q=a b';
    render(<App />);
    const link = await screen.findByRole('link', { name: 'Sign in with Microsoft' });
    const href = new URL(link.getAttribute('href')!, 'https://ngcdb.example.com');
    expect(href.pathname).toBe('/auth/login');
    expect(href.searchParams.get('next')).toBe('/' + location.hash);
    expect(document.activeElement).toBe(link);

    fireEvent.change(screen.getByLabelText('API token'), { target: { value: 'ngcdb_test' } });
    fireEvent.click(screen.getByText('Use this token'));
    expect(await screen.findByRole('link', { name: 'Your account: token carol (Read only)' })).toBeTruthy();
  });

  it('names an unknown provider single sign-on', async () => {
    config = { sign_in: true };
    render(<App />);
    expect(await screen.findByRole('link', { name: 'Sign in with single sign-on' })).toBeTruthy();
  });

  it('is the token form alone, and asks for no session, where sign-in is off or unknown', async () => {
    for (const c of [{ sign_in: false }, null]) {
      config = c;
      calls = [];
      const { unmount } = render(<App />);
      expect(await screen.findByRole('button', { name: 'Sign in' })).toBeTruthy();
      expect(screen.queryByRole('link', { name: /Sign in with/ })).toBeNull();
      expect(asked('/api/v1/me')).toHaveLength(0);
      unmount();
    }
  });
});

describe('a signed-in person', () => {
  it('is signed in by the cookie, with no token sent, and shown in the rail and on the account page', async () => {
    cookie = ALICE;
    location.hash = '#/account';
    render(<App />);
    const rail = await screen.findByRole('navigation', { name: 'Areas' });
    const account = await within(rail).findByRole('link', { name: 'Your account: Alice Example (Editor)' });
    expect(account.getAttribute('aria-current')).toBe('page');
    expect(within(rail).queryByRole('link', { name: 'Tokens' })).toBeNull();
    expect(await screen.findByRole('heading', { name: 'Alice Example' })).toBeTruthy();
    expect(screen.getByText('Signed in with Microsoft')).toBeTruthy();
    expect(screen.getByText('user:alice')).toBeTruthy();
    for (const c of calls.filter((x) => x.path.startsWith('/api/v1/'))) {
      expect((c.init.headers as Record<string, string>).Authorization).toBeUndefined();
      expect(c.init.credentials).toBe('same-origin');
    }
  });

  it('is told about the role, not a token, when a write is refused', async () => {
    cookie = { ...ALICE, role: 'reader', scopes: ['read'] };
    setSession(true);
    await expect(api('/cis', { method: 'POST', body: {} })).rejects.toThrow('your role only allows reading');
  });

  it('signs out on the server', async () => {
    cookie = ALICE;
    render(<App />);
    fireEvent.click(await screen.findByRole('button', { name: 'Sign out' }));
    expect(await screen.findByText(/You are signed out of ngcdb\. You may still be signed in to Microsoft\./)).toBeTruthy();
    expect(asked('/auth/logout')[0].init).toMatchObject({ method: 'POST', credentials: 'same-origin' });
    await waitFor(() => expect(location.hash).toBe('#/'));
  });

  it('stays signed in when the server could not sign them out', async () => {
    cookie = ALICE;
    logoutStatus = 500;
    render(<App />);
    fireEvent.click(await screen.findByRole('button', { name: 'Sign out' }));
    expect(await screen.findByText(/You are still signed in/)).toBeTruthy();
    expect(screen.getByRole('navigation', { name: 'Areas', hidden: true })).toBeTruthy();
  });

  it('is sent to sign in again, back to the same page, when the session has ended', async () => {
    cookie = ALICE;
    render(<App />);
    await screen.findByRole('link', { name: /Alice Example/ });
    cookie = null;
    document.dispatchEvent(new Event('visibilitychange'));
    expect(await screen.findByText('Your session has ended. Sign in again.')).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Sign in with Microsoft' }).getAttribute('href')).toContain(encodeURIComponent('/#/types'));
  });

  it('becomes whoever another tab signed in as', async () => {
    cookie = ALICE;
    render(<App />);
    await screen.findByRole('link', { name: /Alice Example/ });
    cookie = BOB;
    document.dispatchEvent(new Event('visibilitychange'));
    expect(await screen.findByRole('link', { name: 'Your account: Bob Example (Administrator)' })).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Tokens' })).toBeTruthy();
  });
});

describe('a token', () => {
  it('wins over a session, is forgotten on sign-out, and leaves the session alone', async () => {
    cookie = ALICE;
    setToken('ngcdb_test');
    render(<App />);
    await screen.findByRole('link', { name: 'Your account: token carol (Read only)' });
    for (const c of calls.filter((x) => x.path.startsWith('/api/v1/'))) expect(c.init.credentials).toBe('omit');
    fireEvent.click(screen.getByRole('button', { name: 'Sign out' }));
    expect(await screen.findByText('You are signed out.')).toBeTruthy();
    expect(asked('/auth/logout')).toHaveLength(0);
  });
});
