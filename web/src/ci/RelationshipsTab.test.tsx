// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import type { Host } from '../host';
import type { RelType } from '../schema';
import type { Loaded } from './CIPage';
import type { CI, Rel } from './model';
import { RelationshipsTab } from './RelationshipsTab';

const APP = '00000000-0000-4000-8000-000000000001';
const VM = '00000000-0000-4000-8000-000000000002';
const port = (n: number) => '00000000-0000-4000-8000-00000000010' + n;

const REL_TYPES: RelType[] = [
  { name: 'deployed_on', inverse_name: 'hosts', impact: { direction: 'to_from', mode: 'redundant' } },
  { name: 'exposed_by', inverse_name: 'exposes', impact: { direction: 'to_from', mode: 'full' } },
] as RelType[];

function setup(ports: number) {
  const rels: Rel[] = [{ id: 'r0', type: 'deployed_on', from_ci: APP, to_ci: VM, kind: 'observed', source: 'agent' }];
  const names = new Map([[APP, { id: APP, type: 'application', name: 'shop-web', status: 'active' }], [VM, { id: VM, type: 'vm', name: 'app01', status: 'active' }]]);
  for (let i = 0; i < ports; i++) {
    rels.push({ id: 'p' + i, type: 'exposed_by', from_ci: port(i), to_ci: APP, kind: 'observed', source: 'agent' });
    names.set(port(i), { id: port(i), type: 'endpoint', name: 'app01:' + (8080 + i), status: 'active' });
  }
  const data: Loaded = {
    ci: { id: APP, type: 'application', name: 'shop-web', status: 'active' } as CI,
    types: [{ name: 'endpoint', display_name: 'TCP service', attribute_schema: { 'x-ngcdb-detail': true } }, { name: 'vm', attribute_schema: {} }] as Loaded['types'],
    relTypes: REL_TYPES,
    rels,
    names,
  };
  const host = { api: vi.fn(), query: new URLSearchParams(), changed: vi.fn(), ask: vi.fn() } as unknown as Host;
  render(<RelationshipsTab host={host} data={data} relTypeByName={new Map(REL_TYPES.map((t) => [t.name, t]))} edgeDrift={null} reload={() => {}} />);
}

describe('RelationshipsTab', () => {
  it('folds the edges to a host\'s ports into one row that opens in place', () => {
    setup(3);
    expect(screen.getByText('app01')).toBeTruthy();
    expect(screen.queryByText('app01:8080')).toBeNull();
    const fold = screen.getByRole('button', { name: /3 TCP services/ });
    expect(fold.getAttribute('aria-expanded')).toBe('false');
    fireEvent.click(fold);
    expect(fold.getAttribute('aria-expanded')).toBe('true');
    for (const p of ['app01:8080', 'app01:8081', 'app01:8082']) expect(screen.getByRole('link', { name: p })).toBeTruthy();
  });

  it('lists a single port as it is', () => {
    setup(1);
    expect(screen.queryByRole('button', { name: /TCP service/ })).toBeNull();
    expect(screen.getByRole('link', { name: 'app01:8080' })).toBeTruthy();
  });
});
