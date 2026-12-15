// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import type { Host } from '../host';
import { Dependencies } from './Dependencies';
import { dependencyKey, foundBy, leftover, parseKey, undeclaredRows, type Drift } from './model';

const ci = (n: number, type: string, name: string) => ({ id: '00000000-0000-4000-8000-00000000000' + n, type, name, status: 'active' });
const SHOP = ci(1, 'service', 'shop');
const BILLING = ci(2, 'service', 'billing');
const WEB = ci(3, 'application', 'shop-web');
const DB = ci(4, 'application', 'billing-db');
const APP01 = ci(5, 'vm', 'app01');
const PORT = ci(6, 'endpoint', 'db01:5432');

const path = [
  { from: WEB, relationship: 'deployed_on', to: APP01 },
  { from: APP01, relationship: 'connects_to', to: PORT },
  { from: PORT, relationship: 'exposed_by', to: DB },
];
const pair = (from: typeof SHOP, to: typeof SHOP, rules: string[]) => ({ key: dependencyKey('depends_on', from.id, to.id), from, to, rules, path });
const DISMISSAL = {
  id: 'd1', queue: 'dependency', key: dependencyKey('depends_on', WEB.id, SHOP.id), note: 'health checks only', ci_id: WEB.id,
  actor: 'user:ann', source: 'ui', created_at: '2026-12-01T10:00:00Z',
};
const DRIFT: Drift = { relationships: [{
  relationship: 'depends_on',
  undeclared: [pair(WEB, DB, ['application']), pair(SHOP, BILLING, ['service'])],
  dismissed: [{ ...pair(WEB, SHOP, ['application']), dismissal: DISMISSAL }],
  unseen: [{ from: SHOP, to: WEB }],
  warnings: [],
}] };
const DEPENDS_ON = {
  name: 'depends_on', inverse_name: 'required_by', impact: { direction: 'to_from', mode: 'degraded' },
  attribute_schema: { properties: { impact: { type: 'string', enum: ['full', 'degraded'], 'x-ngcdb-impact-mode': true } } },
};

function hostFor(query: string, api: (path: string, opts?: { method: string; body?: unknown }) => Promise<unknown>) {
  const host = {
    api: vi.fn(api), id: '', query: new URLSearchParams(query), go: vi.fn(), changed: vi.fn(), setActiveList: vi.fn(),
    ask: vi.fn(async () => true),
    cis: async () => ({ cis: [SHOP, BILLING, WEB, DB], truncated: false }),
  } as unknown as Host;
  return { host, api: host.api as ReturnType<typeof vi.fn> };
}

function serve(extra?: (path: string, opts?: { method: string; body?: unknown }) => unknown) {
  return async (path: string, opts?: { method: string; body?: unknown }) => {
    const x = extra?.(path, opts);
    if (x !== undefined) return x;
    if (path === '/edge-drift') return DRIFT;
    if (path === '/dismissals?queue=dependency') return [DISMISSAL, { ...DISMISSAL, id: 'd2', key: dependencyKey('depends_on', DB.id, BILLING.id), note: '' }];
    if (path === '/relationship-types') return [DEPENDS_ON];
    if (path === '/relationships' || path === '/dismissals') return opts?.body;
    throw new Error('unexpected ' + path);
  };
}

describe('dependency model', () => {
  it('lists service pairs first and reads keys back', () => {
    expect(undeclaredRows(DRIFT).map((r) => r.from.name)).toEqual(['shop', 'shop-web']);
    expect(parseKey(DISMISSAL.key)).toEqual({ relationship: 'depends_on', from: WEB.id, to: SHOP.id });
    expect(parseKey('application/cron')).toBeNull();
    expect(leftover([DISMISSAL, { ...DISMISSAL, id: 'd2' }], DRIFT).map((d) => d.id)).toEqual(['d2']);
  });

  it('says which sources report an edge directly', () => {
    const p = pair(SHOP, BILLING, ['observed', 'service']);
    expect(foundBy({ ...p, sources: ['agent'] })).toEqual(['reported directly by agent', 'found by the service rule']);
    expect(foundBy(p)[0]).toBe('reported directly by a collector');
  });
});

describe('Dependencies', () => {
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  Element.prototype.scrollIntoView = vi.fn();

  it('declares the first pair with the impact chosen, showing why it is proposed', async () => {
    const { host, api } = hostFor('', serve());
    render(<Dependencies host={host} />);
    expect(await screen.findByText('Why it is proposed')).toBeTruthy();
    expect(screen.getByText(/Found by the service rule/)).toBeTruthy();
    expect(screen.getAllByText('connects_to').length).toBeGreaterThan(0);
    fireEvent.change(await screen.findByRole('combobox', { name: 'Impact if declared' }), { target: { value: 'full' } });
    fireEvent.click(screen.getByRole('button', { name: 'Declare' }));
    await vi.waitFor(() => expect(api).toHaveBeenCalledWith('/relationships', { method: 'POST', body: {
      type: 'depends_on', from_ci: SHOP.id, to_ci: BILLING.id, kind: 'intended', source: 'ui', attributes: { impact: 'full' } } }));
    expect((await screen.findByRole('status')).textContent).toContain('Declared: shop depends on billing.');
  });

  it('says what a pair was attributed by, or that it is a guess', async () => {
    const drift: Drift = { relationships: [{ ...DRIFT.relationships[0],
      undeclared: [{ ...pair(WEB, DB, ['application']), matched: ['shop-api'] }, { ...pair(SHOP, BILLING, ['service']), guessed: true }] }] };
    const { host } = hostFor('', serve((path) => (path === '/edge-drift' ? drift : undefined)));
    render(<Dependencies host={host} />);
    expect(await screen.findByText(/^A guess: nothing reported/)).toBeTruthy();
    expect(screen.getByText('service (a guess)')).toBeTruthy();
    fireEvent.click(screen.getByText('application', { selector: 'td' }));
    expect(await screen.findByText('shop-api')).toBeTruthy();
  });

  it('lists connections no component claims beside the unseen ones', async () => {
    const drift: Drift = { relationships: [{ ...DRIFT.relationships[0], unseen: [],
      unmatched: [{ from: APP01, to: PORT, attribute: 'processes', values: ['java'] }] }] };
    const { host } = hostFor('view=unseen', serve((path) => (path === '/edge-drift' ? drift : undefined)));
    render(<Dependencies host={host} />);
    expect(await screen.findByText(/Connections no component claims/)).toBeTruthy();
    expect(screen.getByText('java')).toBeTruthy();
  });

  it('dismisses ticked pairs as not dependencies', async () => {
    const { host, api } = hostFor('', serve());
    render(<Dependencies host={host} />);
    fireEvent.click(await screen.findByRole('checkbox', { name: 'Select shop-web depends on billing-db' }));
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss 1' }));
    await vi.waitFor(() => expect(api).toHaveBeenCalledWith('/dismissals', { method: 'POST', body: {
      queue: 'dependency', key: dependencyKey('depends_on', WEB.id, DB.id), ci_id: WEB.id, note: undefined, source: 'ui' } }));
  });

  it('lists dismissed pairs, those no longer seen apart, and proposes one again', async () => {
    const { host, api } = hostFor('view=dismissed', serve((path) => (path.startsWith('/dismissals/') ? null : undefined)));
    render(<Dependencies host={host} />);
    expect(await screen.findByText('health checks only')).toBeTruthy();
    expect(await screen.findByText('billing-db depends on billing')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Propose again' }));
    await vi.waitFor(() => expect(api).toHaveBeenCalledWith('/dismissals/d1?source=ui', { method: 'DELETE' }));
  });

  it('removes a declared dependency nothing confirms', async () => {
    const REL = { id: 'r1', from_ci: SHOP.id, to_ci: WEB.id };
    const OTHER = { id: 'r2', from_ci: SHOP.id, to_ci: DB.id };
    const { host, api } = hostFor('view=unseen', serve((path) => {
      if (path.startsWith('/relationships?')) return [REL, OTHER];
      if (path.startsWith('/relationships/')) return null;
      return undefined;
    }));
    render(<Dependencies host={host} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Remove' }));
    await vi.waitFor(() => expect(api).toHaveBeenCalledWith('/relationships/r1?source=ui', { method: 'DELETE' }));
    expect(api).toHaveBeenCalledWith('/relationships?ci=' + SHOP.id + '&type=depends_on&kind=intended');
    expect(api).not.toHaveBeenCalledWith('/relationships/r2?source=ui', { method: 'DELETE' });
  });
});
