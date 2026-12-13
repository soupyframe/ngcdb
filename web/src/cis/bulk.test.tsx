// SPDX-License-Identifier: AGPL-3.0-only

import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, within } from '@testing-library/react';
import type { Host } from '../host';
import type { CIType } from '../schema';
import type { CI } from '../ci/model';
import { CIList } from './CIList';
import { editableKeys, plan } from './BulkEdit';

const ENV = { type: 'string', enum: ['prod', 'dev'], 'x-ngcdb-labels': { prod: 'Production', dev: 'Development' } };
const VM: CIType = {
  name: 'vm', identity_keys: ['fqdn'],
  attribute_schema: { type: 'object', properties: {
    environment: ENV,
    role: { type: 'array', items: { type: 'string', enum: ['web', 'db'] } },
    fqdn: { type: 'string' },
    memory_mb: { type: 'integer' },
    power_state: { type: 'string', 'x-ngcdb-kinds': ['observed'] },
    disks: { type: 'array', items: { type: 'object' } },
  } },
} as CIType;
const SERVER: CIType = { name: 'server', attribute_schema: { type: 'object', properties: { environment: ENV, rack: { type: 'string' } } } } as CIType;
const types = new Map([['vm', VM], ['server', SERVER]]);

const at = (v: unknown) => ({ intended: { value: v, source: 'ui', updated_at: '2026-12-01T00:00:00Z' } });
const ci = (n: number, name: string, attrs: Record<string, unknown>, extra: Partial<CI> = {}): CI => ({
  id: '00000000-0000-4000-8000-00000000000' + n, type: 'vm', name, status: 'active',
  created_at: '2026-11-01T00:00:00Z', updated_at: '2026-12-01T00:00:00Z',
  attributes: Object.fromEntries(Object.entries(attrs).map(([k, v]) => [k, at(v)])), ...extra,
});
const ROWS = [
  ci(1, 'app01', { environment: 'dev', role: ['web'] }, { tags: ['legacy'] }),
  ci(2, 'app02', { environment: 'prod' }, { owner: 'web team', tags: ['legacy', 'old'] }),
  ci(3, 'db01', { environment: 'dev', role: ['db'] }),
];

describe('bulk edit plan', () => {
  it('offers attributes every selected type has, intended and scalar or a list of scalars', () => {
    expect(editableKeys(ROWS, types)).toEqual(['environment', 'fqdn', 'memory_mb', 'role']);
    expect(editableKeys([ROWS[0], { ...ROWS[1], type: 'server' }], types)).toEqual(['environment']);
  });

  it('works out each CI change and leaves out those already matching', () => {
    const p = plan(ROWS, {
      owner: 'web team', addTags: ['pci'], removeTags: ['old'],
      attrs: [{ key: 'environment', op: 'set', value: 'prod' }, { key: 'role', op: 'add', value: 'web' }, { key: 'memory_mb', op: 'set', value: '2048' }],
    }, types);
    expect(p.map((x) => x.ci.name)).toEqual(['app01', 'app02', 'db01']);
    expect(p[0].owner).toBe('web team');
    expect(p[0].tags).toEqual(['legacy', 'pci']);
    expect(p[0].intended).toEqual({ environment: 'prod', memory_mb: 2048 });
    expect(p[1].owner).toBeUndefined();
    expect(p[1].tags).toEqual(['legacy', 'pci']);
    expect(p[1].intended).toEqual({ role: ['web'], memory_mb: 2048 });
    expect(p[2].intended.role).toEqual(['db', 'web']);
    expect(plan(ROWS, { owner: null, addTags: [], removeTags: [], attrs: [{ key: 'role', op: 'remove', value: 'db' }] }, types)
      .map((x) => [x.ci.name, x.intended.role])).toEqual([['db01', []]]);
  });
});

describe('CI list bulk edit', () => {
  beforeEach(() => {
    localStorage.clear();
    history.replaceState(null, '', '#/cis?type=vm');
    vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
    Element.prototype.scrollIntoView = vi.fn();
  });

  it('edits the ticked CIs after a preview, in one request', async () => {
    const api = vi.fn(async (path: string, opts?: { method: string; body?: unknown }) => {
      if (path === '/types') return [VM];
      if (path === '/cis' && opts?.method === 'PATCH') return { cis: [] };
      throw new Error('unexpected ' + path);
    });
    const changed = vi.fn();
    const host = { api, cis: async () => ({ cis: ROWS, truncated: false }), id: '', query: new URLSearchParams('type=vm'),
      go: vi.fn(), ask: vi.fn(), changed, setActiveList: vi.fn() } as unknown as Host;
    render(<CIList host={host} />);
    expect(await screen.findByRole('link', { name: 'app01' })).toBeTruthy();

    fireEvent.click(screen.getByRole('checkbox', { name: 'Select app01' }));
    fireEvent.click(screen.getByRole('checkbox', { name: 'Select app02' }));
    fireEvent.click(screen.getByRole('button', { name: 'Edit them' }));
    const panel = screen.getByRole('region', { name: 'Edit 2 CIs' });
    fireEvent.change(within(panel).getByLabelText('Attribute'), { target: { value: 'environment' } });
    fireEvent.change(within(panel).getByLabelText('Value'), { target: { value: 'prod' } });
    fireEvent.click(within(panel).getByRole('checkbox', { name: 'old' }));
    expect(within(panel).getByText('2 CIs change.')).toBeTruthy();
    fireEvent.click(within(panel).getByRole('checkbox', { name: 'old' }));
    expect(within(panel).getByText('1 of 2 CIs change; the others already match.')).toBeTruthy();
    fireEvent.click(within(panel).getByRole('checkbox', { name: 'old' }));

    fireEvent.click(within(panel).getByRole('button', { name: 'Apply to 2 CIs' }));
    await vi.waitFor(() => expect(api).toHaveBeenCalledWith('/cis', { method: 'PATCH', body: { source: 'ui', changes: [
      { id: ROWS[0].id, intended: { environment: 'prod' } },
      { id: ROWS[1].id, tags: ['legacy'] },
    ] } }));
    expect(await screen.findByText('Updated 2 CIs.')).toBeTruthy();
    expect(changed).toHaveBeenCalled();
  });
});
