// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import type { Host } from '../host';
import { PrefixFormPage, hostsOnly } from './PrefixForm';
import type { CI } from '../ci/model';
import { VLANFormPage } from './VLANForm';
import type { Prefix, VLAN } from './model';

const V100: VLAN = { id: '00000000-0000-4000-8000-000000000100', vid: 100, name: 'servers', site: 'dc1', description: '', updated_at: '2026-11-21T08:00:00Z' };
const V200: VLAN = { id: '00000000-0000-4000-8000-000000000200', vid: 200, name: 'storage', site: 'dc2', description: '', updated_at: '2026-11-21T08:00:00Z' };
const P: Prefix = { id: '00000000-0000-4000-8000-000000000001', prefix: '192.0.2.0/24', status: 'active', vlan_id: V100.id, site: 'dc1', description: 'servers', updated_at: '2026-11-21T08:00:00Z' };

function hostFor(id: string, query: string, api: (path: string, opts?: { method: string; body?: unknown }) => Promise<unknown>) {
  const go = vi.fn();
  const host = { api: vi.fn(api), id, query: new URLSearchParams(query), go } as unknown as Host;
  return { host, go, api: host.api as ReturnType<typeof vi.fn> };
}

const apiError = (message: string, details?: string[]) => Object.assign(new Error(message), { details });

describe('PrefixForm', () => {
  it('creates a prefix on the VLAN it was opened from', async () => {
    const { host, go, api } = hostFor('', 'vlan=' + V100.id + '&site=dc1', async (path, opts) => {
      if (path === '/vlans') return [V100, V200];
      if (path === '/prefixes' && opts?.method === 'POST') return { ...P, id: '00000000-0000-4000-8000-000000000009', prefix: '198.51.100.0/24' };
      throw new Error('unexpected ' + path);
    });
    render(<PrefixFormPage host={host} />);
    fireEvent.change(await screen.findByLabelText('Prefix'), { target: { value: ' 198.51.100.0/24 ' } });
    expect((screen.getByLabelText('VLAN') as HTMLSelectElement).value).toBe(V100.id);
    fireEvent.click(screen.getByRole('button', { name: 'Create prefix' }));
    await vi.waitFor(() => expect(go).toHaveBeenCalled());
    expect(api).toHaveBeenCalledWith('/prefixes', { method: 'POST', body: {
      prefix: '198.51.100.0/24', status: 'active', vlan_id: V100.id, site: 'dc1', description: '',
      name: '', owner: '', gateway: '', scan: false, scanner_ci: '', source: 'ui',
    } });
    expect(go).toHaveBeenCalledWith('#/ipam/prefixes?sel=00000000-0000-4000-8000-000000000009', 'Created 198.51.100.0/24.');
  });

  it("puts the server's problem on the prefix field", async () => {
    const { host } = hostFor(P.id, '', async (path, opts) => {
      if (path === '/vlans') return [V100];
      if (path === '/prefixes/' + P.id && !opts) return P;
      throw apiError('validation failed', ['prefix "192.0.2.1/24" has host bits set; did you mean 192.0.2.0/24?']);
    });
    render(<PrefixFormPage host={host} />);
    const input = await screen.findByLabelText('Prefix');
    expect((input as HTMLInputElement).value).toBe('192.0.2.0/24');
    fireEvent.change(input, { target: { value: '192.0.2.1/24' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }));
    expect(await screen.findByText(/has host bits set/)).toBeTruthy();
    expect(input.getAttribute('aria-invalid')).toBe('true');
  });

  it('warns when the VLAN is at another site', async () => {
    const { host } = hostFor('', 'site=dc1', async (path) => {
      if (path === '/vlans') return [V100, V200];
      throw new Error('unexpected ' + path);
    });
    render(<PrefixFormPage host={host} />);
    fireEvent.change(await screen.findByLabelText('VLAN'), { target: { value: V200.id } });
    expect(screen.getByText('This VLAN is at dc2, not dc1.')).toBeTruthy();
  });
});

describe('VLANForm', () => {
  it('checks the VLAN ID before asking the server', async () => {
    const { host, api } = hostFor('', '', async () => { throw new Error('unexpected'); });
    render(<VLANFormPage host={host} />);
    fireEvent.change(screen.getByLabelText('VLAN ID'), { target: { value: '5000' } });
    fireEvent.click(screen.getByRole('button', { name: 'Create VLAN' }));
    expect(await screen.findByText('a whole number from 1 to 4094')).toBeTruthy();
    expect(api).not.toHaveBeenCalled();
  });

  it('says which VLAN already exists', async () => {
    const { host } = hostFor('', 'site=dc1', async () => { throw apiError('already exists (vlan_site_vid_key)'); });
    render(<VLANFormPage host={host} />);
    fireEvent.change(screen.getByLabelText('VLAN ID'), { target: { value: '100' } });
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'servers' } });
    fireEvent.click(screen.getByRole('button', { name: 'Create VLAN' }));
    expect(await screen.findByText(/VLAN 100 already exists at dc1/)).toBeTruthy();
  });
});

// The agent reports a host's endpoints and containers too; only hosts
// (types with x-ngcdb-inventory) can scan.
describe('hostsOnly', () => {
  it('keeps CIs of host types', () => {
    const ci = (name: string, type: string) => ({ id: name, name, type }) as CI;
    const types = [
      { name: 'server', attribute_schema: { type: 'object', 'x-ngcdb-inventory': true } },
      { name: 'vm', attribute_schema: { type: 'object', 'x-ngcdb-inventory': true } },
      { name: 'endpoint', attribute_schema: { type: 'object' } },
    ];
    const got = hostsOnly([ci('hv-01', 'server'), ci('app01:443', 'endpoint'), ci('app01', 'vm'), ci('web', 'container')], types);
    expect(got.map((c) => c.name)).toEqual(['hv-01', 'app01']);
  });
});
