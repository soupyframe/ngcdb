// SPDX-License-Identifier: AGPL-3.0-only

import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, within } from '@testing-library/react';
import type { Host } from '../host';
import type { CIType } from '../schema';
import type { CI } from '../ci/model';
import { CIList } from './CIList';
import { columns, defaultColumns, nextSort, savedView, sortRows, toCSV } from './table';

const VM: CIType = {
  name: 'vm', identity_keys: ['smbios_uuid', 'fqdn'],
  attribute_schema: { type: 'object', properties: {
    environment: { type: 'string', enum: ['prod', 'test'] },
    fqdn: { type: 'string' }, smbios_uuid: { type: 'string' }, memory_mb: { type: 'integer' },
  } },
} as CIType;

const at = (v: unknown) => ({ intended: { value: v, source: 'ui', updated_at: '2026-12-01T00:00:00Z' } });
function ci(name: string, attrs: Record<string, unknown>, extra: Partial<CI> = {}): CI {
  return {
    id: '00000000-0000-4000-8000-0000000000' + String(name.length).padStart(2, '0') + name.charCodeAt(name.length - 1).toString(16).padStart(2, '0'),
    type: 'vm', name, status: 'active', created_at: '2026-11-01T00:00:00Z', updated_at: '2026-12-01T00:00:00Z',
    attributes: Object.fromEntries(Object.entries(attrs).map(([k, v]) => [k, at(v)])), ...extra,
  };
}
const ROWS = [
  ci('app10', { environment: 'prod', fqdn: 'app10.example.local', memory_mb: 4096 }),
  ci('app2', { environment: 'test', fqdn: 'app2.example.local', memory_mb: 16384 }),
  ci('app3', { environment: 'prod', memory_mb: 512 }, { owner: 'web team', tags: ['pci'] }),
];
const types = new Map([['vm', VM]]);

describe('table', () => {
  it('picks the default columns from the schema and the rows', () => {
    expect(defaultColumns(ROWS, VM)).toEqual(['environment', 'ci.status', 'fqdn', 'ci.updated']);
    expect(defaultColumns(ROWS, undefined)).toEqual(['environment', 'ci.type', 'ci.status', 'ci.updated']);
  });

  it('shows the columns the type chose instead of its identity keys', () => {
    const chosen = { ...VM, attribute_schema: { ...VM.attribute_schema, 'x-ngcdb-columns': ['ips', 'role', 'os', 'gone'], properties: {
      ...(VM.attribute_schema!.properties as Record<string, object>), ips: { type: 'array', items: { type: 'string', format: 'ipv4' } }, role: { type: 'string' }, os: { type: 'string' },
    } } } as CIType;
    const full = { environment: 'prod', smbios_uuid: 'aaaa', fqdn: 'app1.example.local', ips: ['192.0.2.11'], role: 'web', os: 'Debian 13' };
    const calm = [ci('app1', full), ci('app2', { ips: ['192.0.2.12'] })];
    expect(defaultColumns(calm, chosen)).toEqual(['environment', 'ci.status', 'ips', 'role', 'os']);
    // One no listed CI has a value for gives its place to Updated.
    expect(defaultColumns([calm[1]], chosen)).toEqual(['ci.status', 'ips', 'ci.updated']);

    // Drift gets no column of its own when these fill the table: it is
    // under the status then, and only there.
    const drifting = [ci('app1', full, { drift: [{ key: 'os' }] as CI['drift'] })];
    const ids = defaultColumns(drifting, chosen);
    expect(ids).toEqual(['environment', 'ci.status', 'ips', 'role', 'os']);
    const status = (shown: string[]) => {
      const { container, unmount } = render(<>{columns(shown, new Map([['vm', chosen]]), chosen).find((c) => c.id === 'ci.status')!.cell(drifting[0])}</>);
      const text = container.textContent;
      unmount();
      return text;
    };
    expect(status(ids)).toContain('1 drift');
    expect(status([...ids, 'ci.drift'])).not.toContain('drift');
  });

  it('sorts numbers as numbers, names naturally, missing values last', () => {
    const names = (rs: CI[]) => rs.map((c) => c.name);
    expect(names(sortRows(ROWS, '', types))).toEqual(['app2', 'app3', 'app10']);
    expect(names(sortRows(ROWS, 'memory_mb', types))).toEqual(['app3', 'app10', 'app2']);
    expect(names(sortRows(ROWS, '-memory_mb', types))).toEqual(['app2', 'app10', 'app3']);
    expect(names(sortRows(ROWS, 'fqdn', types))).toEqual(['app2', 'app10', 'app3']);
    expect(names(sortRows(ROWS, '-fqdn', types))).toEqual(['app10', 'app2', 'app3']);
    expect(nextSort('', 'fqdn')).toBe('fqdn');
    expect(nextSort('fqdn', 'fqdn')).toBe('-fqdn');
    expect(nextSort('-fqdn', 'fqdn')).toBe('');
  });

  it('exports CSV with the view columns, quoted and safe from formulas', () => {
    const rows = [ci('a,b', { fqdn: '=cmd()' }, { tags: ['x', 'y'] })];
    const csv = toCSV(rows, ['fqdn', 'ci.tags', 'memory_mb'], types, VM).split('\r\n');
    expect(csv[0]).toBe('Name,FQDN,Tags,Memory MB,ID');
    expect(csv[1]).toBe('"a,b",\'=cmd(),x; y,,' + rows[0].id);
  });
});

describe('CI list', () => {
  beforeEach(() => {
    localStorage.clear();
    history.replaceState(null, '', '#/cis?type=vm');
    vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
    Element.prototype.scrollIntoView = vi.fn();
  });

  const host = (query: string) => ({
    api: vi.fn(async (path: string) => { if (path === '/types') return [VM]; throw new Error('unexpected ' + path); }),
    cis: async () => ({ cis: ROWS, truncated: false }),
    id: '', query: new URLSearchParams(query), go: vi.fn(), ask: vi.fn(), changed: vi.fn(), setActiveList: vi.fn(),
  }) as unknown as Host;
  const names = () => within(screen.getByRole('table')).getAllByRole('link').map((a) => a.textContent);

  it('sorts by a heading, adds a column, and keeps the view in the URL and the browser', async () => {
    render(<CIList host={host('type=vm')} />);
    expect(await screen.findByRole('link', { name: 'app2' })).toBeTruthy();
    expect(names()).toEqual(['app2', 'app3', 'app10']);

    fireEvent.click(screen.getByRole('button', { name: 'FQDN' }));
    expect(names()).toEqual(['app2', 'app10', 'app3']);
    fireEvent.click(screen.getByRole('button', { name: /FQDN/ }));
    expect(names()).toEqual(['app10', 'app2', 'app3']);
    expect(screen.getByRole('columnheader', { name: /FQDN/ }).getAttribute('aria-sort')).toBe('descending');
    fireEvent.click(screen.getByRole('button', { name: /FQDN/ }));
    expect(names()).toEqual(['app2', 'app3', 'app10']);
    fireEvent.click(screen.getByRole('button', { name: /FQDN/ }));
    expect(screen.getByRole('columnheader', { name: /FQDN/ }).getAttribute('aria-sort')).toBe('ascending');
    expect(location.hash).toContain('sort=fqdn');

    fireEvent.click(screen.getByText('Columns'));
    fireEvent.click(screen.getByRole('checkbox', { name: 'Memory MB' }));
    expect(screen.getByRole('columnheader', { name: /Memory MB/ })).toBeTruthy();
    expect(within(screen.getByRole('table')).getByText('16384')).toBeTruthy();
    expect(new URLSearchParams(location.hash.split('?')[1]).get('cols')).toBe('environment,ci.status,fqdn,ci.updated,memory_mb');
    expect(savedView('vm')).toEqual({ cols: ['environment', 'ci.status', 'fqdn', 'ci.updated', 'memory_mb'], sort: 'fqdn' });

    fireEvent.click(screen.getByRole('button', { name: 'Back to the default columns' }));
    expect(screen.queryByRole('columnheader', { name: /Memory MB/ })).toBeNull();
  });

  it('opens a type as this browser left it, and says so in the URL', async () => {
    localStorage.setItem('ngcdb.ciList.view.vm', JSON.stringify({ cols: ['memory_mb'], sort: '-memory_mb' }));
    render(<CIList host={host('type=vm')} />);
    expect(await screen.findByRole('link', { name: 'app2' })).toBeTruthy();
    expect(screen.getAllByRole('columnheader').map((h) => h.textContent).filter(Boolean)).toEqual(['Name', 'Memory MB ▼']);
    const p = new URLSearchParams(location.hash.split('?')[1]);
    expect([p.get('cols'), p.get('sort')]).toEqual(['memory_mb', '-memory_mb']);
  });

  it('opens with the view a link names, dropping unknown columns', async () => {
    render(<CIList host={host('type=vm&cols=memory_mb,nope,ci.owner&sort=-memory_mb')} />);
    expect(await screen.findByRole('link', { name: 'app2' })).toBeTruthy();
    expect(screen.getAllByRole('columnheader').map((h) => h.textContent).filter(Boolean)).toEqual(['Name', 'Memory MB ▼', 'Owner']);
    expect(names()).toEqual(['app2', 'app10', 'app3']);
  });
});
