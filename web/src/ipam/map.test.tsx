// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import type { Host } from '../host';
import { PrefixMapPage, cellText, type MapCell, type PrefixMapData } from './PrefixMap';
import type { Prefix } from './model';

const PID = '00000000-0000-4000-8000-000000000001';
const P: Prefix = { id: PID, prefix: '192.0.2.0/29', status: 'active', vlan_id: null, site: '', description: '', updated_at: '2026-12-01T08:00:00Z' };

function cells(allocated: boolean): MapCell[] {
  const uses = ['network', 'gateway', 'ci', 'free', 'free', 'seen', 'free', 'broadcast'];
  return uses.map((use, i) => {
    const c: MapCell = { address: '192.0.2.' + i, use };
    if (use === 'ci') c.cis = [{ id: 'c1', type: 'vm', name: 'app01', status: 'active' }];
    if (use === 'seen') c.seen = [{ id: 's1', address: c.address, source: 'agent', methods: ['icmp'], first_seen: '2026-11-30T08:00:00Z', last_seen: '2026-12-01T08:00:00Z' }];
    if (i === 3 && allocated) {
      c.use = 'record';
      c.record = { id: 'r1', address: c.address, status: 'active', ci_id: null, dns_name: 'app02.example.local', description: '', updated_at: '2026-12-01T08:00:00Z' };
    }
    return c;
  });
}

describe('cellText', () => {
  it('shows the part of the address that changes in a block', () => {
    expect(cellText('192.0.2.17')).toBe('17');
    expect(cellText('2001:db8::1:ff')).toBe('ff');
    expect(cellText('2001:db8::')).toBe('0');
  });
});

describe('Address map', () => {
  it('draws the block by use and allocates a free address picked on it', async () => {
    let allocated = false;
    const api = vi.fn(async (path: string, opts?: { method: string; body?: Record<string, unknown> }) => {
      if (path === '/prefixes/' + PID + '/map') {
        return { prefix: P, block: P.prefix, prev: null, next: null, cells: cells(allocated), ranges: [], children: [] } satisfies PrefixMapData;
      }
      if (path === '/prefixes/' + PID + '/allocate' && opts?.method === 'POST') { allocated = true; return { id: 'r1' }; }
      throw new Error('unexpected ' + path);
    });
    const host = { api, id: PID, query: new URLSearchParams(), go: vi.fn(), ask: vi.fn(), changed: vi.fn(), setActiveList: vi.fn(),
      cis: async () => ({ cis: [], truncated: false }) } as unknown as Host;
    render(<PrefixMapPage host={host} />);

    expect(await screen.findByRole('button', { name: '192.0.2.2: app01' })).toBeTruthy();
    expect(screen.getByText(/Free 3/)).toBeTruthy();
    expect(screen.getByRole('button', { name: '192.0.2.5: seen, unknown' })).toBeTruthy();

    fireEvent.click(screen.getByRole('button', { name: '192.0.2.3: free' }));
    fireEvent.change(screen.getByLabelText('DNS name'), { target: { value: 'app02.example.local' } });
    fireEvent.click(screen.getByRole('button', { name: 'Allocate 192.0.2.3' }));
    await vi.waitFor(() => expect(api).toHaveBeenCalledWith('/prefixes/' + PID + '/allocate', {
      method: 'POST',
      body: { address: '192.0.2.3', status: 'active', ci_id: '', dns_name: 'app02.example.local', description: '', source: 'ui' },
    }));
    expect(await screen.findByText('Allocated 192.0.2.3.')).toBeTruthy();
    expect(await screen.findByRole('button', { name: '192.0.2.3: record, active, app02.example.local' })).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Edit record' }).getAttribute('href')).toBe('#/ipam/addresses/r1/edit');
  });
});
