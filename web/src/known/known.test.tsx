// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import type { Host } from '../host';
import { KnownErrorFormPage } from './KnownErrorForm';
import { listPath, viewOf, type KnownError } from './model';

const APP01 = { id: '00000000-0000-4000-8000-000000000001', type: 'vm', name: 'app01', status: 'active' };
const DB01 = { id: '00000000-0000-4000-8000-000000000002', type: 'vm', name: 'db01', status: 'active' };
const KE: KnownError = {
  id: '00000000-0000-4000-8000-0000000000e1', ref: 'KE-000001', title: 'Backups time out', status: 'open',
  symptoms: '', cause: '', workaround: '', solution: '', problem_ref: '', fix_ref: '', ci_ids: [APP01.id], cis: [APP01],
  created_at: '2026-11-28T08:00:00Z', updated_at: '2026-11-28T08:00:00Z',
};

function hostFor(id: string, query: string, api: (path: string, opts?: { method: string; body?: unknown }) => Promise<unknown>) {
  const go = vi.fn();
  const host = {
    api: vi.fn(api), id, query: new URLSearchParams(query), go,
    cis: async () => ({ cis: [APP01, DB01], truncated: false }),
  } as unknown as Host;
  return { host, go, api: host.api as ReturnType<typeof vi.fn> };
}

describe('known error model', () => {
  it('lists all but retired ones by default', () => {
    expect(viewOf(null)).toBe('current');
    expect(viewOf('bogus')).toBe('current');
    expect(listPath('current')).toBe('/known-errors?status=open%2Cworkaround%2Cfixed&limit=1000');
    expect(listPath('unresolved')).toBe('/known-errors?status=open%2Cworkaround&limit=1000');
    expect(listPath('all')).toBe('/known-errors?limit=1000');
  });
});

describe('KnownErrorForm', () => {
  it('records one for the CI it was opened from, with another added', async () => {
    const { host, go, api } = hostFor('', 'ci=' + APP01.id, async (path, opts) => {
      if (path === '/known-errors' && opts?.method === 'POST') return { ...KE, ci_ids: [APP01.id, DB01.id] };
      throw new Error('unexpected ' + path);
    });
    render(<KnownErrorFormPage host={host} />);
    expect(await screen.findByRole('link', { name: 'app01' })).toBeTruthy();
    fireEvent.change(screen.getByLabelText('Title'), { target: { value: ' Backups time out ' } });
    fireEvent.change(screen.getByLabelText('Workaround'), { target: { value: 'Run it at 02:00' } });
    fireEvent.change(screen.getByLabelText('Add a CI'), { target: { value: 'db' } });
    fireEvent.click(await screen.findByRole('button', { name: 'db01' }));
    fireEvent.click(screen.getByRole('button', { name: 'Record known error' }));
    await vi.waitFor(() => expect(go).toHaveBeenCalled());
    expect(api).toHaveBeenCalledWith('/known-errors', { method: 'POST', body: {
      title: 'Backups time out', status: 'open', symptoms: '', cause: '', workaround: 'Run it at 02:00', solution: '',
      problem_ref: '', fix_ref: '', ci_ids: [APP01.id, DB01.id], source: 'ui',
    } });
    expect(go).toHaveBeenCalledWith('#/known-errors?view=&sel=' + KE.id, 'Recorded KE-000001.');
  });

  it('needs a title before asking the server', async () => {
    const { host, api } = hostFor('', '', async () => { throw new Error('unexpected'); });
    render(<KnownErrorFormPage host={host} />);
    fireEvent.click(screen.getByRole('button', { name: 'Record known error' }));
    expect(await screen.findByText(/say what goes wrong/)).toBeTruthy();
    expect(api).not.toHaveBeenCalledWith('/known-errors', expect.anything());
  });

  it('edits one: removes a CI and marks it fixed', async () => {
    const { host, go, api } = hostFor(KE.id, '', async (path, opts) => {
      if (path === '/known-errors/' + KE.id && !opts) return KE;
      if (path === '/known-errors/' + KE.id && opts?.method === 'PATCH') return { ...KE, status: 'fixed', ci_ids: [] };
      throw new Error('unexpected ' + path);
    });
    render(<KnownErrorFormPage host={host} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Remove app01' }));
    fireEvent.change(screen.getByLabelText('Status'), { target: { value: 'fixed' } });
    fireEvent.change(screen.getByLabelText('Fixed by'), { target: { value: 'CR-000042' } });
    fireEvent.change(screen.getByLabelText('Solution'), { target: { value: 'Upgrade the storage firmware.' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }));
    await vi.waitFor(() => expect(go).toHaveBeenCalled());
    expect(api).toHaveBeenLastCalledWith('/known-errors/' + KE.id, { method: 'PATCH', body: expect.objectContaining({
      status: 'fixed', fix_ref: 'CR-000042', solution: 'Upgrade the storage firmware.', ci_ids: [],
    }) });
    expect(go).toHaveBeenCalledWith('#/known-errors?view=&sel=' + KE.id, 'Saved KE-000001.');
  });
});
