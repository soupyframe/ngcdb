// SPDX-License-Identifier: AGPL-3.0-only

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { Menu } from './Nav';
import { clearCaches } from './data';
import { setToken } from './api';

const ID = '00000000-0000-4000-8000-000000000001';

const ci = (n: number, type: string) => ({
  id: '00000000-0000-4000-8000-' + String(n).padStart(12, '0'), type, name: type + n,
  status: 'active', tags: [], attributes: {}, drift: [],
});
const grouped = (name: string, display: string, group: string) =>
  ({ name, display_name: display, attribute_schema: { type: 'object', 'x-ngcdb-menu-group': group } });

describe('Menu', () => {
  let failing = 1;
  let types: unknown[] = [];
  let cis: unknown[] = [];
  const fetchMock = vi.fn(async (url: string) => {
    const path = url.replace(/^\/api\/v1/, '');
    const body =
      path === '/types' ? types
        : path.startsWith('/cis?limit=') ? cis
          : { policies: [{ failures: failing ? [{ ci: { id: ID } }] : [] }] };
    return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } });
  });

  beforeEach(() => {
    vi.stubGlobal('fetch', fetchMock);
    clearCaches();
    localStorage.clear();
    setToken('ngcdb_test');
    failing = 1;
    types = [{ name: 'vm', display_name: 'VMs' }];
    cis = [{ id: ID, type: 'vm', name: 'app01', status: 'active', tags: [], attributes: {}, drift: [] }];
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    setToken('');
  });

  it('reads its counts again when the page comes back into view, not only after a write here', async () => {
    render(<Menu area="cis" nav="" version={0} />);
    const link = () => screen.getByRole('link', { name: /Non-compliant/ });
    await waitFor(() => expect(link().textContent).toBe('Non-compliant (1)'));

    // An ingest run fixed it elsewhere; the cache has run out meanwhile.
    failing = 0;
    clearCaches();
    document.dispatchEvent(new Event('visibilitychange'));
    await waitFor(() => expect(link().textContent).toBe('Non-compliant (0)'));
  });

  it('reads the count as "label (n)", not "labeln"', async () => {
    render(<Menu area="cis" nav="" version={0} />);
    await waitFor(() => expect(screen.getByRole('link', { name: 'VMs (1)' })).toBeTruthy());
  });

  describe('types', () => {
    beforeEach(() => {
      types = [
        { name: 'vm', display_name: 'Virtual machine' },
        { name: 'application', display_name: 'Component' },
        { name: 'certificate', display_name: 'TLS certificate' },
        // A type no code knows, with no group: listed like the others.
        { name: 'printer' },
        grouped('storage_account', 'Storage account', 'Azure'),
        grouped('aks_cluster', 'AKS cluster', 'Azure'),
        grouped('endpoint', 'TCP service', 'Details'),
      ];
      cis = [ci(1, 'vm'), ci(2, 'vm'), ci(3, 'application'), ci(4, 'printer'), ci(5, 'storage_account'), ci(6, 'endpoint'), ci(7, 'endpoint')];
    });

    const ungrouped = () => within(screen.getByRole('heading', { name: 'CIs' }).closest('section')!)
      .getAllByRole('link').map((a) => a.textContent);

    it('lists ungrouped types by label, folding the ones with no CIs', async () => {
      render(<Menu area="cis" nav="" version={0} />);
      await waitFor(() => expect(ungrouped()).toEqual(['Overview', 'All (7)', 'Component (1)', 'printer (1)', 'Virtual machine (2)']));
      const more = screen.getByRole('button', { name: '1 empty type' });
      expect(more.getAttribute('aria-expanded')).toBe('false');
      fireEvent.click(more);
      expect(ungrouped()).toContain('TLS certificate (0)');
    });

    it('folds each menu group under a heading with its total', async () => {
      render(<Menu area="cis" nav="" version={0} />);
      const azure = await screen.findByRole('button', { name: /^Azure/ });
      expect(azure.textContent).toBe('Azure (1)');
      expect(screen.getByRole('button', { name: /^Details/ }).textContent).toBe('Details (2)');
      expect(screen.queryByRole('link', { name: /Storage account/ })).toBeNull();

      fireEvent.click(azure);
      expect(azure.getAttribute('aria-expanded')).toBe('true');
      expect(screen.getByRole('link', { name: 'Storage account (1)' })).toBeTruthy();
      expect(screen.queryByRole('link', { name: /AKS cluster/ })).toBeNull(); // empty, folded in the group
      expect(JSON.parse(localStorage.getItem('ngcdb.menu.open') || '[]')).toEqual(['group:Azure']);

      fireEvent.click(azure);
      expect(screen.queryByRole('link', { name: /Storage account/ })).toBeNull();
    });

    it('opens the group of the type being looked at, and shows it even with no CIs', async () => {
      render(<Menu area="cis" nav="cis:aks_cluster" version={0} />);
      const link = await screen.findByRole('link', { name: 'AKS cluster (0)' });
      expect(link.getAttribute('aria-current')).toBe('page');
      expect(screen.getByRole('button', { name: /^Azure/ }).getAttribute('aria-expanded')).toBe('true');
      // The group still folds by hand.
      fireEvent.click(screen.getByRole('button', { name: /^Azure/ }));
      expect(screen.queryByRole('link', { name: /AKS cluster/ })).toBeNull();
    });
  });
});
