// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, within } from '@testing-library/react';
import type { Host } from '../host';
import type { ImpactResponse } from '../impact';
import type { CI } from './model';
import { ImpactTab } from './OtherTabs';

const HV = '00000000-0000-4000-8000-000000000001';
const VM = '00000000-0000-4000-8000-000000000002';
const APP = '00000000-0000-4000-8000-000000000003';
const PORT = '00000000-0000-4000-8000-000000000004';

const answer: ImpactResponse = {
  start: [{ id: HV, type: 'server', name: 'hv-01', status: 'active' }],
  impacted: [
    { ci: { id: VM, type: 'vm', name: 'app01', status: 'active', owner: 'web-team' }, impact: 'full', depth: 1, via: { relationship: 'runs_on', ci: HV } },
    { ci: { id: PORT, type: 'endpoint', name: 'app01:443', status: 'active' }, impact: 'full', depth: 2, via: { relationship: 'listens_on', ci: VM } },
    { ci: { id: APP, type: 'application', name: 'shop-web', status: 'active' }, impact: 'degraded', depth: 2, via: { relationship: 'deployed_on', ci: VM }, groups: [{ relationship: 'deployed_on', members: 2, down: 1 }] },
  ],
  summary: { total: 3, full: 2, degraded: 1, already_down: 0, by_type: { vm: 1, endpoint: 1, application: 1 }, owners: ['web-team'], named: [] },
  assumed: [],
};

function setup() {
  const api = vi.fn(async (path: string) => {
    if (path === '/cis/' + HV + '/impact?details=include') return answer;
    if (path === '/types') return [{ name: 'endpoint', display_name: 'TCP service', attribute_schema: { 'x-ngcdb-detail': true } }];
    if (path === '/relationship-types') return [];
    throw new Error('unexpected ' + path);
  });
  const host = { api, query: new URLSearchParams() } as unknown as Host;
  render(<ImpactTab host={host} ci={{ id: HV, type: 'server', name: 'hv-01', status: 'active' } as CI} />);
  return api;
}

describe('ImpactTab', () => {
  it("shows What if's answer for this CI: tiles, the graph with ports folded, and the chain to a CI", async () => {
    setup();
    expect(await screen.findByText('Affected')).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Open in What if…' }).getAttribute('href')).toBe('#/impact?ci=' + HV);
    expect(await screen.findByText(/1 TCP service CI not drawn/)).toBeTruthy();
    // Counted as shown: the folded port is not among the affected.
    expect(screen.getByText('Affected').parentElement!.textContent).toBe('2Affected1 application, 1 vm');

    fireEvent.click(screen.getByRole('radio', { name: 'list' }));
    const table = screen.getByRole('table');
    expect(within(table).queryByText('app01:443')).toBeNull();
    fireEvent.click(within(table).getByText('shop-web').closest('tr')!);
    expect(screen.getByText(/1 of 2 down, 1 left/)).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Take this down too' }).getAttribute('href')).toBe('#/impact?ci=' + HV + ',' + APP);

    fireEvent.click(screen.getByRole('button', { name: 'Show them' }));
    expect(within(screen.getByRole('table')).getByText('app01:443')).toBeTruthy();
    expect(screen.getByText('Affected').parentElement!.textContent).toContain('3Affected');
  });
});
