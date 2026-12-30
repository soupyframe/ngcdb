// SPDX-License-Identifier: AGPL-3.0-only

import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import type { Host } from '../host';
import { People, type Person } from './People';

const id = (n: number) => '00000000-0000-4000-8000-00000000000' + n;
const base = { issuer: 'https://idp.example.com', created_at: '2026-11-01T08:00:00Z', last_sign_in_at: '2026-11-23T08:00:00Z' };
const ERIN: Person = { ...base, id: id(1), handle: 'erin@example.com', display_name: 'Erin', email: 'erin@example.com', disabled: false, sessions: 1, role: 'admin', sessions_end_at: '2099-01-01T00:00:00Z' };
const BOB: Person = { ...base, id: id(2), handle: 'bob@example.com', display_name: 'Bob', email: 'bob@example.com', disabled: false, sessions: 2, role: 'editor', sessions_end_at: '2099-01-01T00:00:00Z' };
const GONE: Person = { ...base, id: id(3), handle: 'gone@example.com', display_name: '', email: '', disabled: true, sessions: 0 };

function hostFor(query: string, people: Person[], answer = true, fail = '') {
  const go = vi.fn();
  const ask = vi.fn(async (_opts: { title: string; body: string }) => answer);
  const api = vi.fn(async (path: string, opts?: { method: string; body?: unknown }) => {
    if (path === '/users') return people;
    if (path === '/me') return { id: ERIN.id };
    if (opts && fail) throw new Error(fail);
    if (opts) return {};
    throw new Error('unexpected ' + path);
  });
  const host = { api, id: '', query: new URLSearchParams(query), go, ask, changed: vi.fn(), setActiveList: vi.fn() } as unknown as Host;
  return { host, go, ask, api };
}
const calls = (api: ReturnType<typeof vi.fn>) => api.mock.calls.filter((c) => c[1]);
const button = (name: string) => screen.queryByRole('button', { name });

beforeEach(() => {
  location.hash = '#/people';
  Element.prototype.scrollIntoView = vi.fn();
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
});

describe('People', () => {
  it('lists who has signed in, and what they may do now', async () => {
    const { host } = hostFor('sel=' + BOB.id, [BOB, ERIN, GONE]);
    render(<People host={host} />);
    await screen.findByRole('heading', { name: 'People' });
    expect(screen.getByText('3 people')).toBeTruthy();
    expect(screen.getByText('(you)')).toBeTruthy();
    expect(screen.getByText(/^2 open sessions/)).toBeTruthy();
    expect(screen.getByRole('link', { name: 'the tokens they made' }).getAttribute('href')).toBe('#/audit?entity=api_token&op=create&actor=user%3Abob%40example.com');
    fireEvent.click(screen.getByRole('radio', { name: 'disabled' }));
    expect(screen.getByText('1 person')).toBeTruthy();
    expect(button('Enable')).toBeTruthy();
    expect(button('Disable')).toBeNull();
    expect(button('Sign out everywhere')).toBeNull();
  });

  it('disables someone after asking, and says their tokens still work', async () => {
    const { host, api, ask, go } = hostFor('sel=' + BOB.id, [BOB, ERIN]);
    render(<People host={host} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Disable' }));
    await waitFor(() => expect(go).toHaveBeenCalledWith('#/people?sel=' + BOB.id, 'Disabled Bob.'));
    expect(ask.mock.calls[0][0].body).toMatch(/API tokens they hold keep working/);
    expect(calls(api)).toEqual([['/users/' + BOB.id, { method: 'PATCH', body: { disabled: true, source: 'ui' } }]]);
  });

  it('enables someone again', async () => {
    const { host, api, go } = hostFor('sel=' + GONE.id, [GONE, ERIN]);
    render(<People host={host} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Enable' }));
    await waitFor(() => expect(go).toHaveBeenCalledWith('#/people?sel=' + GONE.id, 'Enabled gone@example.com.'));
    expect(calls(api)).toEqual([['/users/' + GONE.id, { method: 'PATCH', body: { disabled: false, source: 'ui' } }]]);
  });

  it('signs someone out everywhere, and does nothing when declined', async () => {
    const no = hostFor('sel=' + BOB.id, [BOB, ERIN], false);
    const { unmount } = render(<People host={no.host} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Sign out everywhere' }));
    await waitFor(() => expect(no.ask).toHaveBeenCalled());
    expect(calls(no.api)).toEqual([]);
    unmount();
    const { host, api, go } = hostFor('sel=' + BOB.id, [BOB, ERIN]);
    render(<People host={host} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Sign out everywhere' }));
    await waitFor(() => expect(go).toHaveBeenCalledWith('#/people?sel=' + BOB.id, 'Signed Bob out.'));
    expect(calls(api)).toEqual([['/users/' + BOB.id + '/sessions?source=ui', { method: 'DELETE' }]]);
  });

  it('never offers to disable yourself', async () => {
    const { host } = hostFor('sel=' + ERIN.id, [ERIN]);
    render(<People host={host} />);
    expect(await screen.findByRole('button', { name: 'Sign out everywhere' })).toBeTruthy();
    expect(button('Disable')).toBeNull();
  });

  it('shows why a change failed, and an empty server', async () => {
    const { host, ask, go } = hostFor('sel=' + BOB.id, [BOB], true, '403: no');
    const { unmount } = render(<People host={host} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Disable' }));
    await waitFor(() => expect(ask).toHaveBeenCalledTimes(2));
    expect(ask.mock.calls[1][0].body).toBe('403: no');
    expect(go).not.toHaveBeenCalled();
    unmount();
    render(<People host={hostFor('', []).host} />);
    expect(await screen.findByText(/Nobody has signed in yet/)).toBeTruthy();
  });
});
