// SPDX-License-Identifier: AGPL-3.0-only

import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, within } from '@testing-library/react';
import type { Host } from '../host';
import { TokenFormPage } from './TokenForm';
import { Tokens } from './Tokens';
import { accessLabel, accessOf, expiryOptions, grantText, parseScope, statusOf, type Token } from './model';

const id = (n: number) => '00000000-0000-4000-8000-00000000000' + n;
const base = { created_at: '2026-11-01T08:00:00Z' };
const ME: Token = { ...base, id: id(1), name: 'alice', scopes: ['read', 'write', 'admin'], last_used_at: '2026-11-23T08:00:00Z', expires_at: '2099-01-01T00:00:00Z' };
const BOB: Token = { ...base, id: id(2), name: 'bob', scopes: ['read'] };
const HOST1: Token = { ...base, id: id(3), name: 'agent:app01', scopes: ['ingest'], grant: { source: 'agent', scope: { host: 'app01' }, types: ['vm'] } };
const OLD: Token = { ...base, id: id(4), name: 'old', scopes: ['read', 'write'], expires_at: '2020-01-01T00:00:00Z' };
const GONE: Token = { ...base, id: id(5), name: 'gone', scopes: ['read'], revoked_at: '2026-11-02T08:00:00Z' };

type Api = (path: string, opts?: { method: string; body?: unknown }) => Promise<unknown>;

function hostFor(query: string, api: Api, answer = true) {
  const go = vi.fn();
  const ask = vi.fn(async (_opts: { title: string; body: string }) => answer);
  const host = { api: vi.fn(api), id: '', query: new URLSearchParams(query), go, ask, changed: vi.fn(), setActiveList: vi.fn() } as unknown as Host;
  return { host, go, ask, api: host.api as unknown as ReturnType<typeof vi.fn> };
}

const list: Api = async (path, opts) => {
  if (path === '/me') return ME;
  if (path === '/types') return [{ name: 'vm', display_name: 'Virtual machine' }];
  if (path === '/tokens?revoked=true') return [HOST1, ME, BOB, GONE, OLD];
  if (opts?.method === 'DELETE') return {};
  throw new Error('unexpected ' + path);
};

const deleted = (api: ReturnType<typeof vi.fn>) => api.mock.calls.filter((c) => c[1]?.method === 'DELETE').map((c) => c[0]);
const names = () => screen.getAllByRole('checkbox').map((c) => c.getAttribute('aria-label'));

beforeEach(() => {
  location.hash = '#/tokens';
  Element.prototype.scrollIntoView = vi.fn();
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
});

describe('model', () => {
  it('reads a token’s access, status and grant', () => {
    expect([ME, BOB, HOST1, OLD].map(accessOf)).toEqual(['admin', 'read', 'ingest', 'write']);
    expect(accessLabel({ ...BOB, scopes: ['write'] })).toBe('Write only');
    expect([ME, OLD, GONE].map((t) => statusOf(t))).toEqual(['active', 'expired', 'revoked']);
    expect(grantText(HOST1.grant)).toBe('agent · host=app01 · vm');
    const collector = { ...HOST1, scopes: ['collect'], grant: { source: 'proxmox', more_sources: ['proxmox-backup'], types: null } };
    expect(accessLabel(collector)).toBe('Collector');
    expect(grantText(collector.grant)).toBe('proxmox, proxmox-backup');
    expect(expiryOptions('admin').some(([d]) => d === 0)).toBe(false);
    expect(expiryOptions('read').some(([d]) => d === 0)).toBe(true);
  });

  it('parses a scope', () => {
    expect(parseScope('host=app01, site = dc1')).toEqual({ host: 'app01', site: 'dc1' });
    expect(parseScope('a=b=c')).toEqual({ a: 'b=c' });
    expect(parseScope('')).toEqual({});
    expect(parseScope('host')).toBeNull();
    expect(parseScope('=x')).toBeNull();
  });
});

describe('Tokens', () => {
  it('lists active tokens, then others by status and access', async () => {
    const { host } = hostFor('', list);
    render(<Tokens host={host} />);
    await screen.findByRole('heading', { name: 'Tokens' });
    expect(names()).toEqual(['Select agent:app01', 'Select alice', 'Select bob']);
    expect(screen.getByText('(you)')).toBeTruthy();
    expect(screen.getByText('Virtual machine')).toBeTruthy(); // the first row's preview

    fireEvent.change(screen.getByLabelText('Access'), { target: { value: 'ingest' } });
    expect(names()).toEqual(['Select agent:app01']);
    fireEvent.change(screen.getByLabelText('Access'), { target: { value: '' } });
    fireEvent.click(screen.getByRole('radio', { name: 'expired' }));
    expect(names()).toEqual(['Select old']);
    fireEvent.click(screen.getByRole('radio', { name: 'revoked' }));
    expect(screen.queryAllByRole('checkbox')).toEqual([]);
    expect(screen.queryByRole('button', { name: 'Revoke' })).toBeNull();
  });

  it('revokes the selected token after asking', async () => {
    const { host, go, ask, api } = hostFor('sel=' + BOB.id, list);
    render(<Tokens host={host} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Revoke' }));
    await vi.waitFor(() => expect(go).toHaveBeenCalledWith('#/tokens', 'Revoked bob.'));
    expect(ask.mock.calls[0][0].title).toBe('Revoke the token bob?');
    expect(ask.mock.calls[0][0].body).not.toMatch(/signed out/);
    expect(deleted(api)).toEqual(['/tokens/' + BOB.id + '?source=ui']);
  });

  it('revokes nothing when the answer is no', async () => {
    const { host, go, ask, api } = hostFor('sel=' + BOB.id, list, false);
    render(<Tokens host={host} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Revoke' }));
    await vi.waitFor(() => expect(ask).toHaveBeenCalled());
    expect(deleted(api)).toEqual([]);
    expect(go).not.toHaveBeenCalled();
  });

  it('revokes the ticked tokens that are listed, the one in use last', async () => {
    const { host, go, ask, api } = hostFor('', list);
    render(<Tokens host={host} />);
    for (const n of ['alice', 'bob', 'agent:app01']) fireEvent.click(await screen.findByLabelText('Select ' + n));
    // agent:app01 stays ticked but is filtered out, so it is left alone.
    fireEvent.change(screen.getByLabelText('Filter'), { target: { value: 'r' } });
    fireEvent.change(screen.getByLabelText('Filter'), { target: { value: 'ad' } }); // Read only, ADministrator
    await vi.waitFor(() => expect(names()).toEqual(['Select alice', 'Select bob']));
    fireEvent.click(screen.getByRole('button', { name: 'Revoke 2 selected' }));
    await vi.waitFor(() => expect(go).toHaveBeenCalledWith('#/tokens?q=ad', 'Revoked 2 tokens.'));
    expect(ask.mock.calls[0][0].body).toMatch(/alice, bob\..*signed out/);
    expect(deleted(api)).toEqual(['/tokens/' + BOB.id + '?source=ui', '/tokens/' + ME.id + '?source=ui']);
  });

  it('says which could not be revoked', async () => {
    const { host, go, ask } = hostFor('sel=' + ME.id, async (path, opts) => {
      if (opts?.method === 'DELETE') throw new Error('409: conflict: "alice" is the last active admin token');
      return list(path, opts);
    });
    render(<Tokens host={host} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Revoke' }));
    await vi.waitFor(() => expect(ask).toHaveBeenCalledTimes(2));
    expect(ask.mock.calls[1][0].body).toMatch(/last active admin/);
    expect(go).not.toHaveBeenCalled();
  });

  it('shows the server’s refusal to a token without the admin scope', async () => {
    const { host } = hostFor('', async (path) => {
      if (path === '/me') return BOB;
      throw new Error('403: managing tokens needs the "admin" scope');
    });
    render(<Tokens host={host} />);
    expect((await screen.findByRole('alert')).textContent).toMatch(/needs the "admin" scope/);
  });
});

describe('TokenForm', () => {
  const create = () => fireEvent.click(screen.getByRole('button', { name: 'Create token' }));
  const body = (api: ReturnType<typeof vi.fn>) => api.mock.calls.find((c) => c[1]?.method === 'POST')![1].body;

  it('creates a person’s token, expiring by default, and shows the secret once', async () => {
    const { host, api } = hostFor('', async () => ({ ...BOB, name: 'carol', secret: 'ngcdb_shown_once' }));
    render(<TokenFormPage host={host} />);
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: ' carol ' } });
    const before = Date.now();
    create();
    expect(((await screen.findByLabelText('Secret')) as HTMLInputElement).value).toBe('ngcdb_shown_once');
    expect(body(api)).toMatchObject({ name: 'carol', scopes: ['read'], source: 'ui' });
    expect(body(api).grant).toBeUndefined();
    const days = (new Date(body(api).expires_at).getTime() - before) / 86400000;
    expect(days).toBeGreaterThan(89.9);
    expect(days).toBeLessThan(90.1);
    expect(location.hash).not.toMatch(/ngcdb_/);
    expect(screen.getByRole('link', { name: 'Done' }).getAttribute('href')).toBe('#/tokens?sel=' + BOB.id);
  });

  it('falls back to selecting the secret when the browser has no clipboard', async () => {
    vi.stubGlobal('navigator', { ...navigator, clipboard: undefined });
    const { host } = hostFor('', async () => ({ ...BOB, secret: 'ngcdb_x' }));
    render(<TokenFormPage host={host} />);
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'bob' } });
    create();
    fireEvent.click(await screen.findByRole('button', { name: 'Copy' }));
    expect(screen.getByText('Press Ctrl+C to copy.')).toBeTruthy();
    vi.unstubAllGlobals();
  });

  it('asks an ingest token for its source, scope and types', async () => {
    const { host, api } = hostFor('', async (path) => (path === '/types'
      ? [{ name: 'vm', display_name: 'Virtual machine' }, { name: 'server', display_name: 'Server' }]
      : { ...HOST1, secret: 'ngcdb_y' }));
    render(<TokenFormPage host={host} />);
    fireEvent.change(screen.getByLabelText('Access'), { target: { value: 'ingest' } });
    expect((screen.getByLabelText('Expires after') as HTMLSelectElement).value).toBe('0');
    await screen.findByLabelText('Virtual machine');
    create();
    expect(await screen.findByText('pick at least one')).toBeTruthy();
    expect(api).not.toHaveBeenCalledWith('/tokens', expect.anything());

    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'agent:app01' } });
    fireEvent.change(screen.getByLabelText('Source'), { target: { value: 'agent' } });
    fireEvent.change(screen.getByLabelText('Scope'), { target: { value: 'app01' } });
    fireEvent.click(screen.getByLabelText('Virtual machine'));
    create();
    expect(await screen.findByText('write it as key=value')).toBeTruthy();
    fireEvent.change(screen.getByLabelText('Scope'), { target: { value: 'host=app01' } });
    create();
    await screen.findByLabelText('Secret');
    expect(body(api)).toEqual({
      name: 'agent:app01', scopes: ['ingest'], source: 'ui',
      grant: { source: 'agent', scope: { host: 'app01' }, types: ['vm'] },
    });
  });

  it('asks a collector token for its sources only', async () => {
    const { host, api } = hostFor('', async () => ({ ...HOST1, secret: 'ngcdb_z' }));
    render(<TokenFormPage host={host} />);
    fireEvent.change(screen.getByLabelText('Access'), { target: { value: 'collect' } });
    expect((screen.getByLabelText('Expires after') as HTMLSelectElement).value).toBe('0');
    expect(screen.queryByLabelText('Scope')).toBeNull();
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'collect-proxmox' } });
    create();
    expect(await screen.findByText('required')).toBeTruthy();
    expect(api).not.toHaveBeenCalled();
    fireEvent.change(screen.getByLabelText('Sources'), { target: { value: 'proxmox, proxmox-backup' } });
    create();
    await screen.findByLabelText('Secret');
    expect(body(api)).toEqual({
      name: 'collect-proxmox', scopes: ['collect'], source: 'ui',
      grant: { source: 'proxmox', more_sources: ['proxmox-backup'] },
    });
  });

  it('offers an admin token no "Never"', () => {
    const { host } = hostFor('', async () => ({}));
    render(<TokenFormPage host={host} />);
    const options = () => within(screen.getByLabelText('Expires after')).getAllByRole('option').map((o) => o.textContent);
    expect(options()).toContain('Never');
    fireEvent.change(screen.getByLabelText('Access'), { target: { value: 'admin' } });
    expect(options()).not.toContain('Never');
  });

  it('puts a name in use on the name field', async () => {
    const { host } = hostFor('', async () => { throw Object.assign(new Error('409: already exists (api_token_active_name_key)'), { status: 409 }); });
    render(<TokenFormPage host={host} />);
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'bob' } });
    create();
    expect(await screen.findByText(/in use by a token/)).toBeTruthy();
    expect(screen.getByLabelText('Name').getAttribute('aria-invalid')).toBe('true');
  });
});
