// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import type { Host } from '../host';
import { Prefixes } from './Prefixes';
import type { Prefix } from './model';

const AZ: Prefix = {
  id: '00000000-0000-4000-8000-000000000041', prefix: '198.18.1.0/24', status: 'active', vlan_id: null, site: 'westeurope',
  description: 'Azure subnet of vnet-shop', name: 'vnet-shop/app', gateway: '198.18.1.1', updated_at: '2026-12-03T08:00:00Z',
  managed_by: 'azure', external_id: '/subscriptions/x/vnet-shop/subnets/app|198.18.1.0/24',
};
const MINE: Prefix = { ...AZ, id: '00000000-0000-4000-8000-000000000042', prefix: '192.0.2.0/24', name: 'servers', managed_by: '', external_id: '' };

function hostWith(sel: string) {
  const api = vi.fn(async (path: string) => {
    if (path === '/prefixes') return [MINE, AZ];
    if (path === '/vlans') return [];
    if (path.endsWith('/usage')) return { prefix: AZ, size: '256', used: 1, used_percent: 1, addresses: [], ranges: [] };
    if (path.includes('/free')) return { prefix: AZ, addresses: ['198.18.1.4'] };
    return [];
  });
  return {
    api, cis: vi.fn(async () => ({ cis: [], truncated: false })), id: '', query: new URLSearchParams({ sel }),
    go: vi.fn(), ask: vi.fn(), changed: vi.fn(), setActiveList: vi.fn(),
  } as unknown as Host;
}

describe('managed prefixes', () => {
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  Element.prototype.scrollIntoView = vi.fn();

  it('are read-only: no edit, delete, allocation or new subnets', async () => {
    render(<Prefixes host={hostWith(AZ.id)} />);
    expect(await screen.findByText(/Azure masters this prefix/)).toBeTruthy();
    expect(await screen.findByText(/Next free/)).toBeTruthy();
    expect(screen.queryByRole('link', { name: 'Edit' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Delete' })).toBeNull();
    expect(screen.queryByRole('link', { name: 'Allocate next free address' })).toBeNull();
    expect(screen.queryByRole('link', { name: 'New range' })).toBeNull();
    expect(screen.getByRole('link', { name: 'Address map' })).toBeTruthy();
    expect(screen.getAllByText('Azure').length).toBeGreaterThan(0);
  });

  it('leave the prefixes people manage editable', async () => {
    render(<Prefixes host={hostWith(MINE.id)} />);
    expect(await screen.findByRole('link', { name: 'Edit' })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Delete' })).toBeTruthy();
    expect(await screen.findByRole('link', { name: 'Allocate next free address' })).toBeTruthy();
  });
});
