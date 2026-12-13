// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import type { Host } from '../host';
import { PrefixFormPage } from './PrefixForm';
import { RangeFormPage } from './RangeForm';
import { addrBig, overlaps } from './Ranges';
import type { IPRange, Prefix } from './model';

function hostFor(id: string, query: string, api: (path: string, opts?: { method: string; body?: unknown }) => Promise<unknown>) {
  const go = vi.fn();
  const host = { api: vi.fn(api), id, query: new URLSearchParams(query), go } as unknown as Host;
  return { host, go, api: host.api as ReturnType<typeof vi.fn> };
}

const R: IPRange = {
  id: '00000000-0000-4000-8000-000000000031', start_address: '192.0.2.100', end_address: '192.0.2.199', status: 'dhcp',
  name: 'pool', description: '', size: '100', updated_at: '2026-11-30T08:00:00Z',
};
const pfx = (prefix: string) => ({ prefix }) as Prefix;

describe('overlaps', () => {
  it('compares a range with a prefix, IPv4 and IPv6', () => {
    expect(addrBig('192.0.2.1')).toBe(0xc0000201n);
    expect(addrBig('2001:db8::1')).toBe((0x20010db8n << 96n) + 1n);
    expect(overlaps(R, pfx('192.0.2.0/24'))).toBe(true);
    expect(overlaps(R, pfx('192.0.2.128/25'))).toBe(true);
    expect(overlaps(R, pfx('192.0.2.0/26'))).toBe(false);
    expect(overlaps(R, pfx('2001:db8::/32'))).toBe(false);
    expect(overlaps({ ...R, start_address: '2001:db8::10', end_address: '2001:db8::20' }, pfx('2001:db8::/64'))).toBe(true);
  });
});

describe('RangeForm', () => {
  it('creates a DHCP pool and goes back to it', async () => {
    const { host, go, api } = hostFor('', 'prefix=00000000-0000-4000-8000-000000000001', async (path, opts) => {
      if (path === '/ip-ranges' && opts?.method === 'POST') return R;
      throw new Error('unexpected ' + path);
    });
    render(<RangeFormPage host={host} />);
    fireEvent.change(screen.getByLabelText('First address'), { target: { value: ' 192.0.2.100 ' } });
    fireEvent.change(screen.getByLabelText('Last address'), { target: { value: '192.0.2.199' } });
    fireEvent.change(screen.getByLabelText('Status'), { target: { value: 'dhcp' } });
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'pool' } });
    fireEvent.click(screen.getByRole('button', { name: 'Create range' }));
    await vi.waitFor(() => expect(go).toHaveBeenCalled());
    expect(api).toHaveBeenCalledWith('/ip-ranges', { method: 'POST', body: {
      start_address: '192.0.2.100', end_address: '192.0.2.199', status: 'dhcp', name: 'pool', description: '', source: 'ui',
    } });
    expect(go).toHaveBeenCalledWith('#/ipam/ranges?sel=' + R.id, 'Created the range 192.0.2.100 – 192.0.2.199.');
  });

  it('asks for both ends before the server', async () => {
    const { host, api } = hostFor('', '', async () => { throw new Error('unexpected'); });
    render(<RangeFormPage host={host} />);
    fireEvent.change(screen.getByLabelText('First address'), { target: { value: '192.0.2.100' } });
    fireEvent.click(screen.getByRole('button', { name: 'Create range' }));
    expect(await screen.findByText('required')).toBeTruthy();
    expect(api).not.toHaveBeenCalled();
  });

  it("shows the server's overlap conflict", async () => {
    const { host } = hostFor('', '', async () => { throw new Error('conflict: range 192.0.2.150-192.0.2.160 overlaps range 192.0.2.100-192.0.2.199'); });
    render(<RangeFormPage host={host} />);
    fireEvent.change(screen.getByLabelText('First address'), { target: { value: '192.0.2.150' } });
    fireEvent.change(screen.getByLabelText('Last address'), { target: { value: '192.0.2.160' } });
    fireEvent.click(screen.getByRole('button', { name: 'Create range' }));
    expect(await screen.findByText(/overlaps range 192.0.2.100-192.0.2.199/)).toBeTruthy();
  });
});

describe('PrefixForm from a free subnet', () => {
  it('is filled in from the parent, with the subnet fields', async () => {
    const { host, go, api } = hostFor('', 'cidr=198.51.100.16/28&site=dc1&owner=team-infra', async (path, opts) => {
      if (path === '/vlans') return [];
      if (path === '/prefixes' && opts?.method === 'POST') return { ...(opts.body as Prefix), id: '00000000-0000-4000-8000-000000000009' };
      if (path.startsWith('/cis') || path === '/types') return [];
      throw new Error('unexpected ' + path);
    });
    render(<PrefixFormPage host={host} />);
    expect((await screen.findByLabelText('Prefix') as HTMLInputElement).value).toBe('198.51.100.16/28');
    expect((screen.getByLabelText('Owner') as HTMLInputElement).value).toBe('team-infra');
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'mgmt' } });
    fireEvent.change(screen.getByLabelText('Gateway'), { target: { value: '198.51.100.17' } });
    fireEvent.click(screen.getByRole('button', { name: 'Create prefix' }));
    await vi.waitFor(() => expect(go).toHaveBeenCalled());
    expect(api).toHaveBeenCalledWith('/prefixes', { method: 'POST', body: expect.objectContaining({
      prefix: '198.51.100.16/28', site: 'dc1', owner: 'team-infra', name: 'mgmt', gateway: '198.51.100.17',
    }) });
  });
});
