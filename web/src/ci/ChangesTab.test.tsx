// SPDX-License-Identifier: AGPL-3.0-only

import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import type { Host } from '../host';
import type { Loaded } from './CIPage';
import type { ChangesAround, Change } from './model';
import { ChangesTab } from './ChangesTab';

const APP = '00000000-0000-4000-8000-000000000001';
const HV = '00000000-0000-4000-8000-000000000002';
const now = Date.now();
const ago = (h: number) => new Date(now - h * 3600e3).toISOString();

const own: Change[] = [
  { id: 1, at: ago(5), actor: 'token:admin', source: 'ui', entity: 'ci', entity_id: APP, op: 'update', diff: [{ field: 'attributes.memory_mb', old: 2048, new: 4096 }] },
];

const around: ChangesAround = {
  since: ago(24),
  cis: [
    { ci: { id: APP, type: 'vm', name: 'app01', status: 'active' }, depth: 0, upstream: false },
    { ci: { id: HV, type: 'server', name: 'hv-01', status: 'active' }, depth: 1, upstream: true, via: { relationship: 'hosts', ci: APP } },
  ],
  changes: [
    { id: 3, at: ago(1), actor: 'token:proxmox', source: 'proxmox', entity: 'ci', entity_id: HV, op: 'update', touches: [HV], diff: [{ field: 'attributes.cpu_count', old: 16, new: 32 }] },
    { id: 1, at: ago(5), actor: 'token:admin', source: 'ui', entity: 'ci', entity_id: APP, op: 'update', touches: [APP], diff: [{ field: 'attributes.memory_mb', old: 2048, new: 4096 }] },
  ],
  truncated: false,
};

function setup(hash: string) {
  location.hash = hash;
  const api = vi.fn(async (path: string) => {
    if (path.startsWith('/cis/' + APP + '/history')) return own;
    if (path.startsWith('/cis/' + APP + '/changes?')) return around;
    throw new Error('unexpected ' + path);
  });
  const host = { api, query: new URLSearchParams(hash.split('?')[1] || '') } as unknown as Host;
  const data = {
    ci: { id: APP, type: 'vm', name: 'app01', status: 'active', created_at: ago(48), updated_at: ago(5) },
    types: [], relTypes: [], rels: [],
    names: new Map([[APP, { id: APP, type: 'vm', name: 'app01', status: 'active' }]]),
  } as Loaded;
  render(<ChangesTab host={host} data={data} />);
  return api;
}

afterEach(() => { location.hash = ''; });

describe('ChangesTab', () => {
  it("shows the CI's own history by default", async () => {
    const api = setup('#/cis/' + APP + '?at=changes');
    expect(await screen.findByText('memory MB')).toBeTruthy();
    expect(api).toHaveBeenCalledWith('/cis/' + APP + '/history?limit=100');
    expect((screen.getByRole('radio', { name: 'This CI' }) as HTMLInputElement).checked).toBe(true);
  });

  it('opens Nearby on an alert link and asks for its window', async () => {
    const api = setup('#/cis/' + APP + '?at=changes&until=2026-11-20T08:00:00Z&since=7d');
    const row = await screen.findByRole('button', { name: /hv-01/ });
    const path = api.mock.calls[0][0] as string;
    const q = new URLSearchParams(path.split('?')[1]);
    expect(q.get('until')).toBe('2026-11-20T08:00:00Z');
    expect(q.get('since')).toBe('7d');
    expect(q.get('around')).toBe('causes');

    // The change touching only this CI stays in its own history.
    expect(screen.queryByText(/memory MB/)).toBeNull();
    expect(row.textContent).toContain('upstream: hosts app01');
    expect(row.textContent).toContain('CPU count');
    expect(row.getAttribute('aria-expanded')).toBe('false');

    fireEvent.click(row);
    expect(row.getAttribute('aria-expanded')).toBe('true');
    expect(screen.getByText(/By token proxmox through proxmox/)).toBeTruthy();
    expect(screen.getByRole('link', { name: 'hv-01' }).getAttribute('href')).toBe('#/cis/' + HV);
    expect(screen.getByText('32').className).toBe('diff-new');
  });

  it('switches between this CI and nearby, keeping the choice in the URL', async () => {
    const api = setup('#/cis/' + APP + '?at=changes');
    await screen.findByText('memory MB');
    fireEvent.click(screen.getByRole('radio', { name: 'Nearby' }));
    await screen.findByRole('button', { name: /hv-01/ });
    expect(location.hash).toContain('show=nearby');
    fireEvent.click(screen.getByRole('radio', { name: 'any link' }));
    await screen.findByRole('button', { name: /hv-01/ });
    expect(api.mock.calls.at(-1)![0]).toContain('around=all');
    expect(location.hash).toContain('around=all');
  });
});
