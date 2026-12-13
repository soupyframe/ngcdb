// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import type { Host } from '../host';
import { Unseen } from './Unseen';
import type { UnseenRecord } from './model';

const rec = (id: string, address: string, status: string): UnseenRecord => ({
  record: { id, address: address + '/32', status, ci_id: null, dns_name: '', description: 'old printer', updated_at: '2026-10-01T08:00:00Z' },
  prefix: { id: 'p1', prefix: '192.0.2.0/24' },
  swept_since: '2026-10-01T08:00:00Z',
  last_seen: null,
});
const R = [rec('r1', '192.0.2.10', 'reserved'), rec('r2', '192.0.2.11', 'active')];

function hostFor(query: string, api: (path: string, opts?: { method: string; body?: unknown }) => Promise<unknown>) {
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  Element.prototype.scrollIntoView = vi.fn();
  const fn = vi.fn(api);
  const host = {
    api: fn, id: '', query: new URLSearchParams(query), go: vi.fn(), ask: vi.fn(async () => true),
    changed: vi.fn(), setActiveList: vi.fn(), cis: async () => ({ cis: [], truncated: false }),
  } as unknown as Host;
  return { host, api: fn };
}

describe('Unseen records', () => {
  it('keeps one and deletes another', async () => {
    const { host, api } = hostFor('sel=r1', async (path, opts) => {
      if (path === '/unseen-records') return R;
      if (path === '/dismissals' || opts?.method === 'DELETE') return {};
      if (path.startsWith('/cis')) return [];
      throw new Error('unexpected ' + path);
    });
    render(<Unseen host={host} />);
    expect(await screen.findByText('192.0.2.11')).toBeTruthy();
    expect(screen.getAllByText('never').length).toBeGreaterThan(0);
    fireEvent.click(screen.getByRole('button', { name: 'Keep' }));
    await vi.waitFor(() => expect(api).toHaveBeenCalledWith('/dismissals', { method: 'POST',
      body: { queue: 'unseen', key: 'r1', note: '192.0.2.10', source: 'ui' } }));
    await vi.waitFor(() => expect(screen.queryAllByText('192.0.2.10')).toHaveLength(0));
  });

  it('lists kept records and puts one back', async () => {
    const { host, api } = hostFor('view=kept&sel=r1', async (path, opts) => {
      if (path === '/unseen-records?kept=true') return [{ ...R[0], kept: 'd1' }];
      if (opts?.method === 'DELETE') return null;
      if (path.startsWith('/cis')) return [];
      throw new Error('unexpected ' + path);
    });
    render(<Unseen host={host} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Review again' }));
    await vi.waitFor(() => expect(api).toHaveBeenCalledWith('/dismissals/d1?source=ui', { method: 'DELETE' }));
  });
});
