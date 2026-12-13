// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from 'vitest';
import { bandsOf, nearbyOnly, reachedText, tabOf, type NearbyCI, type Rel } from './model';

describe('tabOf', () => {
  it('maps the classic page section names to tabs', () => {
    expect(tabOf(null)).toBe('overview');
    expect(tabOf('edge-drift')).toBe('relationships');
    expect(tabOf('history')).toBe('changes');
    expect(tabOf('changes')).toBe('changes');
    expect(tabOf('packages')).toBe('more');
    expect(tabOf('nonsense')).toBe('overview');
  });
});

describe('bandsOf', () => {
  const rel = (from: string, to: string): Rel => ({ id: 'r', type: 'runs_on', from_ci: from, to_ci: to, kind: 'observed', source: 'proxmox' });
  const runsOn = { name: 'runs_on', impact: { mode: 'full', direction: 'to_from' } } as never;

  it('puts what this CI runs on upstream and what runs on it downstream', () => {
    expect(bandsOf(rel('vm', 'hv'), 'vm', runsOn)).toEqual(['up']);
    expect(bandsOf(rel('vm', 'hv'), 'hv', runsOn)).toEqual(['down']);
  });

  it('puts an edge with no impact in none', () => {
    expect(bandsOf(rel('a', 'b'), 'a', { name: 'x', impact: { mode: 'none', direction: 'both' } } as never)).toEqual(['none']);
    expect(bandsOf(rel('a', 'b'), 'a', undefined)).toEqual(['none']);
  });
});

describe('nearby changes', () => {
  const near = (id: string, name: string, depth: number, upstream: boolean, via?: { relationship: string; ci: string }): NearbyCI =>
    ({ ci: { id, name, type: 'vm', status: 'active' }, depth, upstream, via });

  it('nearbyOnly drops changes that touch only this CI', () => {
    const changes = [{ id: 1, touches: ['me'] }, { id: 2, touches: ['hv'] }, { id: 3, touches: ['me', 'hv'] }];
    expect(nearbyOnly(changes, 'me').map((c) => c.id)).toEqual([2, 3]);
  });

  it('reachedText says how a CI is reached and from where', () => {
    const names = new Map([['me', { name: 'app01' }]]);
    expect(reachedText(near('me', 'app01', 0, false), names)).toBe('this CI');
    expect(reachedText(near('hv', 'hv-01', 1, true, { relationship: 'hosts', ci: 'me' }), names)).toBe('upstream: hosts app01');
    expect(reachedText(near('lb', 'lb-01', 1, false, { relationship: 'routes_to', ci: 'gone' }), names)).toBe('linked: routes to another CI');
  });
});
