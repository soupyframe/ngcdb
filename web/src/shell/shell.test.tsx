// SPDX-License-Identifier: AGPL-3.0-only

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { App } from './App';
import { clearCaches, type Snapshot } from './data';
import { ciListNav, parseHash, route } from './routes';
import { searchHits } from './Search';
import { setToken } from './api';
import type { CI } from '../ci/model';

const ID = '00000000-0000-4000-8000-000000000001';

function at(hash: string) {
  const { parts, query } = parseHash(hash);
  return route(parts, query);
}

describe('route', () => {
  it('maps each hash to its area and menu entry', () => {
    expect(at('')).toMatchObject({ area: 'cis', nav: 'home' });
    expect(at('#/cis?type=vm')).toMatchObject({ area: 'cis', nav: 'cis:vm' });
    expect(at('#/cis/' + ID)).toMatchObject({ area: 'cis', id: ID, ci: ID });
    expect(at('#/cis/' + ID + '/edit')).toMatchObject({ area: 'cis', id: ID });
    expect(at('#/ipam/vlans')).toMatchObject({ area: 'ipam', nav: 'ipam:vlans' });
    expect(at('#/ipam/ranges')).toMatchObject({ area: 'ipam', nav: 'ipam:ranges' });
    expect(at('#/ipam/ranges/abc/edit')).toMatchObject({ area: 'ipam', nav: 'ipam:ranges', id: 'abc' });
    expect(at('#/ipam/addresses/abc/edit')).toMatchObject({ area: 'ipam', id: 'abc' });
    expect(at('#/ipam')).toMatchObject({ area: 'ipam', nav: 'ipam:prefixes' });
    expect(at('#/ipam/prefixes/new')).toMatchObject({ area: 'ipam', nav: 'ipam:prefixes' });
    expect(at('#/ipam/prefixes/abc/edit')).toMatchObject({ area: 'ipam', nav: 'ipam:prefixes', id: 'abc' });
    expect(at('#/ipam/prefixes/abc/map')).toMatchObject({ area: 'ipam', nav: 'ipam:prefixes', id: 'abc' });
    expect(at('#/ipam/vlans/abc/edit')).toMatchObject({ area: 'ipam', nav: 'ipam:vlans', id: 'abc' });
    expect(at('#/compliance/backup-age/edit')).toMatchObject({ area: 'compliance', id: 'backup-age' });
    expect(at('#/contexts/base')).toMatchObject({ area: 'model', nav: 'contexts', id: 'base' });
    expect(at('#/types/vm')).toMatchObject({ area: 'model', nav: 'types', id: 'vm' });
    expect(at('#/impact?ci=' + ID)).toMatchObject({ area: 'impact' });
    expect(at('#/tokens/new')).toMatchObject({ area: 'tokens' });
  });

  it('reports what it cannot draw', () => {
    expect(at('#/cis/app01')).toMatchObject({ page: null, notFound: 'Not a CI id' });
    expect(at('#/nope')).toMatchObject({ page: null, notFound: 'Page not found' });
  });

  it('marks the list a CI filter belongs to', () => {
    expect(ciListNav(new URLSearchParams('drift=1&type=vm'))).toBe('attn:drift');
    expect(ciListNav(new URLSearchParams('status=stale'))).toBe('attn:stale');
    expect(ciListNav(new URLSearchParams('status=stale&type=vm'))).toBe('cis:vm');
  });
});

function ci(name: string, extra: Partial<CI> = {}): CI {
  return { id: name, type: 'vm', name, status: 'active', created_at: '', updated_at: '', ...extra };
}

function snapshot(cis: CI[]): Snapshot {
  return { cis, truncated: false, byID: new Map(cis.map((c) => [c.id, c])), hay: null };
}

describe('searchHits', () => {
  it('ranks exact names, then prefixes, then other values, retired last', () => {
    const all = snapshot([
      ci('xapp'),
      ci('app'),
      ci('app02', { status: 'retired' }),
      ci('app01'),
      ci('db01', { owner: 'app-team' }),
    ]);
    const hits = searchHits('app', all, [], []).filter((h) => h.group === 'CIs').map((h) => h.label);
    expect(hits).toEqual(['app', 'app01', 'xapp', 'db01', 'app02']);
  });

  it('says where a CI matched outside its name, and offers Resolve for an IP', () => {
    const all = snapshot([ci('db01', { attributes: { ip_addresses: { observed: { value: ['192.0.2.7'], source: 'agent', updated_at: '' } } } })]);
    const hits = searchHits('192.0.2.7', all, [], []);
    expect(hits[0]).toMatchObject({ group: 'IPAM', href: '#/ipam/resolve?ip=192.0.2.7' });
    expect(hits[1]).toMatchObject({ label: 'db01', sub: 'vm · active · ip_addresses: 192.0.2.7' });
    expect(hits[hits.length - 1].group).toBe('Packages');
  });
});

describe('App', () => {
  const cis = [ci('app01', { id: ID }), ci('hv-01', { id: 'h1', type: 'server', status: 'stale' })];
  let scopes = ['read', 'write'];
  const fetchMock = vi.fn(async (url: string) => {
    const path = url.replace(/^\/api\/v1/, '');
    const body =
      path === '/types' ? [{ name: 'vm', display_name: 'VMs' }, { name: 'server', display_name: 'Servers' }]
        : path.startsWith('/cis?limit=') ? cis
          : path === '/me' ? { id: 't1', name: 'alice', scopes, created_at: '' }
          : path === '/compliance' ? { policies: [{ failures: [{ ci: { id: ID } }] }] }
            : null;
    if (body === null) return new Response(JSON.stringify({ error: 'not found' }), { status: 404, headers: { 'Content-Type': 'application/json' } });
    return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } });
  });

  beforeEach(() => {
    vi.stubGlobal('fetch', fetchMock);
    clearCaches();
    setToken('');
    location.hash = '#/types';
    scopes = ['read', 'write'];
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    setToken('');
  });

  it('signs in, then shows the rail and the area menu with counts', async () => {
    render(<App />);
    fireEvent.change(await screen.findByLabelText('API token'), { target: { value: 'ngcdb_test' } });
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));

    const rail = await screen.findByRole('navigation', { name: 'Areas' });
    expect(within(rail).getByRole('link', { name: 'Types and contexts' }).getAttribute('aria-current')).toBe('page');
    expect(within(screen.getByRole('navigation', { name: 'Types and contexts' })).getByRole('link', { name: 'CI types' })
      .getAttribute('aria-current')).toBe('page');

    location.hash = '#/cis?type=vm';
    fireEvent(window, new HashChangeEvent('hashchange'));
    const menu = await screen.findByRole('navigation', { name: 'CIs' });
    await waitFor(() => expect(within(menu).getByRole('link', { name: /VMs/ }).textContent).toBe('VMs (1)'));
    expect(within(menu).getByRole('link', { name: /VMs/ }).getAttribute('aria-current')).toBe('page');
    expect(within(menu).getByRole('link', { name: /Stale/ }).textContent).toBe('Stale (1)');
    expect(within(menu).getByRole('link', { name: /Non-compliant/ }).textContent).toBe('Non-compliant (1)');
  });

  it('offers Tokens to a token with the admin scope only', async () => {
    setToken('ngcdb_test');
    const { unmount } = render(<App />);
    await waitFor(() => expect(fetchMock).toHaveBeenCalledWith('/api/v1/me', expect.anything()));
    await screen.findByRole('navigation', { name: 'Areas' });
    expect(screen.queryByRole('link', { name: 'Tokens' })).toBeNull();
    expect(screen.queryByRole('link', { name: 'People' })).toBeNull();
    unmount();

    clearCaches();
    scopes = ['read', 'write', 'admin'];
    render(<App />);
    expect(await screen.findByRole('link', { name: 'Tokens' })).toBeTruthy();
    expect(screen.getByRole('link', { name: 'People' })).toBeTruthy();
  });

  it('focuses the search box on "/" and leaves keys typed into it alone', async () => {
    setToken('ngcdb_test');
    render(<App />);
    const box = screen.getByRole('combobox', { name: /Search/ });
    fireEvent.keyDown(document.body, { key: '/' });
    expect(document.activeElement).toBe(box);
    fireEvent.change(box, { target: { value: 'app0' } });
    const list = await screen.findByRole('listbox', { name: 'Search results' });
    await waitFor(() => expect(within(list).getByRole('option', { name: /app01/ }).getAttribute('aria-selected')).toBe('true'));
    fireEvent.keyDown(box, { key: 'Enter' });
    await waitFor(() => expect(location.hash).toBe('#/cis/' + ID));
  });
});
