// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import type { Host } from '../host';
import { Unknown } from './Unknown';
import type { UnknownAddress } from './model';

const seen = (id: string, source: string, methods: string[]) =>
  ({ id, address: '192.0.2.3', source, methods, first_seen: '2026-11-29T08:00:00Z', last_seen: '2026-11-30T08:00:00Z' });
const U: UnknownAddress[] = [
  { address: '192.0.2.3', prefix: { id: '00000000-0000-4000-8000-000000000001', prefix: '192.0.2.0/24' }, methods: ['arp', 'icmp'],
    first_seen: '2026-11-29T08:00:00Z', last_seen: '2026-11-30T08:00:00Z', sightings: [seen('s1', 'agent', ['icmp']), seen('s2', 'ping', ['arp'])] },
  { address: '198.51.100.7', prefix: null, methods: ['icmp'], first_seen: '2026-11-29T08:00:00Z', last_seen: '2026-11-30T08:00:00Z',
    sightings: [{ ...seen('s3', 'agent', ['icmp']), address: '198.51.100.7' }] },
];

describe('Unknown addresses', () => {
  it('lists them, records one, and forgets one by deleting every sighting', async () => {
    vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
    Element.prototype.scrollIntoView = vi.fn();
    const api = vi.fn(async (path: string, opts?: { method: string }) => {
      if (path === '/unknown-addresses') return U;
      if (opts?.method === 'DELETE') return null;
      throw new Error('unexpected ' + path);
    });
    const host = { api, id: '', query: new URLSearchParams('sel=192.0.2.3'), go: vi.fn(), ask: vi.fn(async () => true),
      changed: vi.fn(), setActiveList: vi.fn() } as unknown as Host;
    render(<Unknown host={host} />);
    expect(await screen.findByText('198.51.100.7')).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Record it' }).getAttribute('href')).toBe('#/ipam/addresses/new?address=192.0.2.3');
    fireEvent.click(screen.getByRole('button', { name: 'Forget' }));
    await vi.waitFor(() => expect(api).toHaveBeenCalledWith('/seen-addresses/s2?source=ui', { method: 'DELETE' }));
    expect(api).toHaveBeenCalledWith('/seen-addresses/s1?source=ui', { method: 'DELETE' });
    await vi.waitFor(() => expect(screen.queryAllByText('192.0.2.3')).toHaveLength(0));
  });
});
