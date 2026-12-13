// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import type { Host } from '../host';
import { ChangeRequestFormPage } from './ChangeRequestForm';
import { fromLocalInput, inView, listPath, movesOf, toLocalInput, viewOf, type ChangeRequest } from './model';

const APP01 = { id: '00000000-0000-4000-8000-000000000001', type: 'vm', name: 'app01', status: 'active' };
const DB01 = { id: '00000000-0000-4000-8000-000000000002', type: 'vm', name: 'db01', status: 'active' };
const CR: ChangeRequest = {
  id: '00000000-0000-4000-8000-0000000000c1', ref: 'CR-000001', title: 'Patch app01', status: 'draft',
  description: '', requester: 'alice', implementer: '', manager: '', risk: 'low', impact: 'low', backout_plan: '',
  planned_start: null, planned_end: null, decided_by: '', decided_at: null, decision_note: '', started_at: null,
  ended_at: null, outcome: '', cis: [{ ci_id: APP01.id, outage: 'outage', type: 'vm', name: 'app01', status: 'active' }],
  needs_approval: false, pre_approved: false, created_at: '2026-12-01T08:00:00Z', updated_at: '2026-12-01T08:00:00Z',
};

function hostFor(id: string, query: string, api: (path: string, opts?: { method: string; body?: unknown }) => Promise<unknown>) {
  const go = vi.fn();
  const host = {
    api: vi.fn(api), id, query: new URLSearchParams(query), go,
    cis: async () => ({ cis: [APP01, DB01], truncated: false }),
  } as unknown as Host;
  return { host, go, api: host.api as ReturnType<typeof vi.fn> };
}

describe('change request model', () => {
  it('lists open ones by default', () => {
    expect(viewOf(null)).toBe('open');
    expect(listPath('open')).toBe('/change-requests?status=draft%2Csubmitted%2Capproved%2Cin_progress&limit=1000');
    expect(listPath('all')).toBe('/change-requests?limit=1000');
    expect(inView('open', 'failed')).toBe(false);
    expect(inView('all', 'failed')).toBe(true);
  });

  it('offers the moves each status allows', () => {
    expect(movesOf({ status: 'draft', needs_approval: true }).map((m) => m.label)).toEqual(['Submit for approval', 'Cancel change']);
    expect(movesOf({ status: 'submitted', needs_approval: true }).map((m) => m.to)).toEqual(['approved', 'rejected', 'draft', 'cancelled']);
    expect(movesOf({ status: 'in_progress', needs_approval: false }).find((m) => m.to === 'failed')?.note).toBe('required');
    expect(movesOf({ status: 'succeeded', needs_approval: false })).toEqual([]);
  });

  it('turns datetime-local values into UTC and back', () => {
    const iso = fromLocalInput('2026-12-05T22:00');
    expect(iso).toMatch(/Z$/);
    expect(toLocalInput(iso)).toBe('2026-12-05T22:00');
    expect(fromLocalInput('')).toBe('');
    expect(toLocalInput(null)).toBe('');
  });
});

describe('ChangeRequestForm', () => {
  it('raises one for the CI it was opened from, adds what the impact reaches, and submits it', async () => {
    const { host, go, api } = hostFor('', 'ci=' + APP01.id, async (path, opts) => {
      if (path.startsWith('/impact?')) {
        return { start: [APP01], impacted: [{ ci: DB01, impact: 'degraded', depth: 1, via: { relationship: 'depends_on', ci: APP01.id } }], summary: {}, assumed: [] };
      }
      if (path.startsWith('/change-requests/conflicts?')) return [];
      if (path === '/change-requests' && opts?.method === 'POST') return CR;
      if (path === '/change-requests/' + CR.id + '/transition') return { ...CR, status: 'approved', pre_approved: true };
      throw new Error('unexpected ' + path);
    });
    render(<ChangeRequestFormPage host={host} />);
    expect(await screen.findByRole('link', { name: 'app01' })).toBeTruthy();
    fireEvent.change(screen.getByLabelText('Title'), { target: { value: ' Patch app01 ' } });
    fireEvent.change(screen.getByLabelText('Planned start'), { target: { value: '2026-12-05T22:00' } });
    fireEvent.change(screen.getByLabelText('Planned end'), { target: { value: '2026-12-05T23:00' } });
    fireEvent.change(screen.getByLabelText('Expected outage of app01'), { target: { value: 'outage' } });
    fireEvent.click(screen.getByRole('button', { name: 'Check what else they reach' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Add db01' }));
    fireEvent.click(screen.getByRole('button', { name: 'Save and submit' }));
    await vi.waitFor(() => expect(go).toHaveBeenCalled());
    expect(api).toHaveBeenCalledWith('/change-requests', { method: 'POST', body: expect.objectContaining({
      title: 'Patch app01', risk: 'low', impact: 'low',
      planned_start: fromLocalInput('2026-12-05T22:00'), planned_end: fromLocalInput('2026-12-05T23:00'),
      cis: [{ ci_id: APP01.id, outage: 'outage' }, { ci_id: DB01.id, outage: 'degraded' }], source: 'ui',
    }) });
    expect(api).toHaveBeenCalledWith('/change-requests/' + CR.id + '/transition', { method: 'POST', body: { to: 'submitted', source: 'ui' } });
    expect(go).toHaveBeenCalledWith('#/change-requests?view=all&sel=' + CR.id, expect.stringContaining('pre-approved'));
  });

  it('asks for the manager when the risk is high, and checks the window before asking the server', async () => {
    const { host, api } = hostFor('', '', async () => []);
    render(<ChangeRequestFormPage host={host} />);
    fireEvent.change(screen.getByLabelText('Risk'), { target: { value: 'high' } });
    expect(screen.getByText(/waits for the manager to approve it/)).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Save and submit for approval' })).toBeTruthy();
    fireEvent.change(screen.getByLabelText('Title'), { target: { value: 'Replace the core switch' } });
    fireEvent.change(screen.getByLabelText('Planned start'), { target: { value: '2026-12-05T22:00' } });
    fireEvent.change(screen.getByLabelText('Planned end'), { target: { value: '2026-12-05T21:00' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save as draft' }));
    expect(await screen.findByText(/must be after the start/)).toBeTruthy();
    expect(api).not.toHaveBeenCalledWith('/change-requests', expect.anything());
  });

  it('shows changes that overlap on the same CIs', async () => {
    const other = { id: '00000000-0000-4000-8000-0000000000c2', ref: 'CR-000002', title: 'Move app01', status: 'approved',
      planned_start: '2026-12-05T21:30:00Z', planned_end: '2026-12-05T23:30:00Z', ci_ids: [APP01.id] };
    const { host, api } = hostFor(CR.id, '', async (path) => {
      if (path === '/change-requests/' + CR.id) return { ...CR, planned_start: '2026-12-05T21:00:00Z', planned_end: '2026-12-05T22:00:00Z' };
      if (path.startsWith('/change-requests/conflicts?')) return [other];
      throw new Error('unexpected ' + path);
    });
    render(<ChangeRequestFormPage host={host} />);
    expect(await screen.findByText(/Overlaps another change/)).toBeTruthy();
    expect(screen.getByRole('link', { name: 'CR-000002 Move app01' })).toBeTruthy();
    const q = api.mock.calls.map((c) => c[0] as string).find((p) => p.startsWith('/change-requests/conflicts?'))!;
    expect(new URLSearchParams(q.split('?')[1]).get('exclude')).toBe(CR.id);
  });

  it('keeps parts under their component, sets their outage together and removes them with it', async () => {
    const withParts = { ...CR, cis: [
      { ci_id: APP01.id, outage: 'none' as const, type: 'vm', name: 'app01', status: 'active' },
      { ci_id: DB01.id, outage: 'none' as const, via: APP01.id, type: 'vm', name: 'db01', status: 'active' },
    ] };
    const { host, api } = hostFor(CR.id, '', async (path, opts) => {
      if (path === '/change-requests/' + CR.id && !opts) return withParts;
      if (path.startsWith('/change-requests/conflicts?')) return [];
      if (path === '/types') return [];
      if (opts?.method === 'PATCH') return CR;
      throw new Error('unexpected ' + path);
    });
    render(<ChangeRequestFormPage host={host} />);
    expect(await screen.findByText(/part of app01/)).toBeTruthy();
    fireEvent.change(screen.getByLabelText('Expected outage of app01 and its parts'), { target: { value: 'degraded' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save draft' }));
    await vi.waitFor(() => expect(api).toHaveBeenCalledWith('/change-requests/' + CR.id, { method: 'PATCH', body: expect.objectContaining({
      cis: [{ ci_id: APP01.id, outage: 'degraded' }, { ci_id: DB01.id, outage: 'degraded', via: APP01.id }],
    }) }));
    fireEvent.click(screen.getByRole('button', { name: 'Remove app01 and its parts' }));
    expect(screen.getByText(/No CIs yet/)).toBeTruthy();
  });
});
