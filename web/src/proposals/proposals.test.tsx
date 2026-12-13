// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import type { Host } from '../host';
import { Proposals } from './Proposals';
import { CIFormPage } from '../ciform/CIForm';
import { componentLabel, describeKey, globMatch, offers, matches, patternProblem, suggestPattern, type Proposal } from './model';

const DB01 = { id: '00000000-0000-4000-8000-000000000001', type: 'vm', name: 'db01', status: 'active' };
const DB02 = { id: '00000000-0000-4000-8000-000000000002', type: 'vm', name: 'db02', status: 'active' };
const ORDERS = { id: '00000000-0000-4000-8000-0000000000a1', type: 'application', name: 'Orders DB', status: 'active' };
const entry = { name: 'postgresql.service', display_name: 'PostgreSQL', process: 'postgres', listen_ports: [5432], state: 'running' };
const PG: Proposal = {
  key: 'application/postgresql.service', type: 'application', relationship: 'deployed_on', list: 'services',
  name: 'postgresql.service', display_name: 'PostgreSQL', process: 'postgres',
  hosts: [
    { ...DB01, key: 'application/postgresql.service@' + DB01.id, environment: 'prod', entry },
    { ...DB02, key: 'application/postgresql.service@' + DB02.id, environment: 'prod', entry: { ...entry, listen_ports: [5433] } },
  ],
  components: [ORDERS],
};
const APP_TYPE = {
  name: 'application', display_name: 'Component', identity_keys: ['name'],
  attribute_schema: {
    type: 'object', 'x-ngcdb-placed-via': 'deployed_on', 'x-ngcdb-name-keys': ['name', 'processes', 'services'],
    properties: {
      environment: { type: 'string', enum: ['prod', 'dev'] },
      listen_ports: { type: 'array', items: { type: 'integer' } },
      processes: { type: 'array', items: { type: 'string' } },
      services: { type: 'array', items: { type: 'string' } },
    },
  },
};

function hostFor(id: string, query: string, api: (path: string, opts?: { method: string; body?: unknown }) => Promise<unknown>) {
  const go = vi.fn();
  const host = {
    api: vi.fn(api), id, query: new URLSearchParams(query), go, changed: vi.fn(), setActiveList: vi.fn(),
    ask: vi.fn(async () => true),
    cis: async () => ({ cis: [DB01, DB02, ORDERS], truncated: false }),
  } as unknown as Host;
  return { host, go, api: host.api as ReturnType<typeof vi.fn> };
}

describe('proposal model', () => {
  it('reads dismissal keys', () => {
    expect(describeKey('application/postgresql.service')).toEqual({ type: 'application', name: 'postgresql.service', host: '' });
    expect(describeKey('application/a@b/c@' + DB01.id)).toEqual({ type: 'application', name: 'a@b/c', host: DB01.id });
  });
});

describe('Proposals', () => {
  it('adds the hosts to the component known by the name, and dismisses on one host', async () => {
    vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
    Element.prototype.scrollIntoView = vi.fn();
    const { host, api } = hostFor('', '', async (path, opts) => {
      if (path === '/proposals') return { proposals: [PG], dismissed: 0 };
      if (path === '/dismissals?queue=placement') return [];
      if (path === '/relationships' || path === '/dismissals') return opts?.body;
      throw new Error('unexpected ' + path);
    });
    render(<Proposals host={host} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Add 2 hosts to Orders DB' }));
    await vi.waitFor(() => expect(screen.getByRole('status').textContent).toContain('Orders DB deployed on 2 more hosts.'));
    for (const h of [DB01, DB02]) {
      expect(api).toHaveBeenCalledWith('/relationships', { method: 'POST', body: {
        type: 'deployed_on', from_ci: ORDERS.id, to_ci: h.id, kind: 'intended', source: 'ui' } });
    }
    expect(screen.getByRole('link', { name: 'Create component' }).getAttribute('href'))
      .toBe('#/cis/new?type=application&proposal=application%2Fpostgresql.service');

    fireEvent.click(screen.getAllByRole('button', { name: 'Not here' })[1]);
    await vi.waitFor(() => expect(api).toHaveBeenCalledWith('/dismissals', { method: 'POST', body: {
      queue: 'placement', key: PG.hosts[1].key, ci_id: DB02.id, source: 'ui' } }));
  });
});

describe('Proposals with same-named components', () => {
  it('tells them apart by environment and offers each the hosts of its own', async () => {
    vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
    Element.prototype.scrollIntoView = vi.fn();
    const DEV = { ...ORDERS, id: '00000000-0000-4000-8000-0000000000a2', environment: 'dev' };
    const STG = { ...ORDERS, id: '00000000-0000-4000-8000-0000000000a3', environment: 'staging' };
    const DB03 = { ...DB01, id: '00000000-0000-4000-8000-000000000003', name: 'db03' };
    const hostOf = (h: typeof DB01, environment: string) => ({ ...h, key: PG.key + '@' + h.id, environment, entry });
    const two: Proposal = { ...PG, hosts: [hostOf(DB01, 'staging'), hostOf(DB02, 'dev'), hostOf(DB03, 'staging')], components: [DEV, STG] };
    expect(offers(two).map((o) => [o.label, o.hosts.map((h) => h.name)])).toEqual([
      ['Orders DB (dev)', ['db02']],
      ['Orders DB (staging)', ['db01', 'db03']],
    ]);
    // A component in an environment none of the hosts are in is offered them all, after the others.
    const prod = { ...two, hosts: [hostOf(DB01, 'staging')], components: [{ ...DEV, environment: 'prod' }, STG] };
    expect(offers(prod).map((o) => [o.label, o.hosts.length])).toEqual([['Orders DB (staging)', 1], ['Orders DB (prod)', 1]]);
    // One component keeps its plain name.
    expect(componentLabel(PG, ORDERS)).toBe('Orders DB');

    const { host, api } = hostFor('', '', async (path, opts) => {
      if (path === '/proposals') return { proposals: [two], dismissed: 0 };
      if (path === '/dismissals?queue=placement') return [];
      if (path === '/relationships') return opts?.body;
      throw new Error('unexpected ' + path);
    });
    render(<Proposals host={host} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Add 2 hosts to Orders DB (staging)' }));
    await vi.waitFor(() => expect(screen.getByRole('status').textContent).toContain('Orders DB (staging) deployed on 2 more hosts.'));
    const linked = api.mock.calls.filter(([p]) => p === '/relationships').map(([, o]) => (o as { body: { from_ci: string; to_ci: string } }).body);
    expect(linked.map((b) => [b.from_ci, b.to_ci])).toEqual([[STG.id, DB01.id], [STG.id, DB03.id]]);
  });
});

describe('CIForm from a proposal', () => {
  it('fills in the service and places the new component on every host', async () => {
    const created = { ...ORDERS, id: '00000000-0000-4000-8000-0000000000a2', name: 'PostgreSQL' };
    const { host, go, api } = hostFor('', 'type=application&proposal=' + encodeURIComponent(PG.key), async (path, opts) => {
      if (path === '/types') return [APP_TYPE];
      if (path === '/relationship-types') return [{ name: 'deployed_on', from_types: ['application'], to_types: ['vm'] }];
      if (path === '/proposals') return { proposals: [PG], dismissed: 0 };
      if (path === '/cis' && opts?.method === 'POST') return created;
      if (path === '/relationships') return {};
      throw new Error('unexpected ' + path);
    });
    render(<CIFormPage host={host} />);
    expect(await screen.findByText(/Filled in from PostgreSQL/)).toBeTruthy();
    expect(screen.queryByText('Runs on')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Create CI' }));
    await vi.waitFor(() => expect(go).toHaveBeenCalled());
    expect(api).toHaveBeenCalledWith('/cis', { method: 'POST', body: {
      type: 'application', name: 'PostgreSQL', status: 'active', owner: '', tags: [], source: 'ui',
      intended: { environment: 'prod', listen_ports: [5432, 5433], processes: ['postgres'], services: ['postgresql.service'] },
    } });
    for (const h of [DB01, DB02]) {
      expect(api).toHaveBeenCalledWith('/relationships', { method: 'POST', body: {
        type: 'deployed_on', from_ci: created.id, to_ci: h.id, kind: 'intended', source: 'ui' } });
    }
  });
});

describe('pattern helpers', () => {
  it('match by name or display name, ignoring case', () => {
    const defender = { name: 'WinDefend', display_name: 'Microsoft Defender Antivirus Service' };
    expect(matches('microsoft defender*', defender)).toBe(true);
    expect(matches('WIN*', defender)).toBe(true);
    expect(matches('*Edge*', defender)).toBe(false);
    expect(globMatch('a*b*c', 'axxbyyc')).toBe(true);
    expect(globMatch('a*b*c', 'axxcyyb')).toBe(false);
  });
  it('check and suggest patterns', () => {
    expect(patternProblem('uhssvc')).toMatch(/Use \*/);
    expect(patternProblem('ab*')).toMatch(/three/);
    expect(patternProblem('x*@y')).toMatch(/@/);
    expect(patternProblem('Microsoft Defender*')).toBe('');
    expect(suggestPattern({ name: 'GoogleUpdaterService159.0.8140.0', display_name: 'Google Updater Service (GoogleUpdaterService159.0.8140.0)' }))
      .toBe('Google Updater Service*');
    expect(suggestPattern({ name: 'GoogleUpdaterService159.0.8140.0' })).toBe('GoogleUpdaterService*');
  });
});

describe('Proposals dismissing several', () => {
  const svc = (key: string, name: string, display: string): Proposal => ({
    key: 'application/' + key, type: 'application', relationship: 'deployed_on', list: 'services', name, display_name: display,
    hosts: [{ ...DB01, key: 'application/' + key + '@' + DB01.id, entry: { name, display_name: display } }], components: [],
  });
  const LIST = [
    svc('windefend', 'WinDefend', 'Microsoft Defender Antivirus Service'),
    svc('mdcoresvc', 'mdcoresvc', 'Microsoft Defender Core Service'),
    svc('uhssvc', 'uhssvc', 'Microsoft Update Health Service'),
  ];
  const setup = () => {
    vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
    Element.prototype.scrollIntoView = vi.fn();
    return hostFor('', '', async (path, opts) => {
      if (path === '/proposals') return { proposals: LIST, dismissed: 0 };
      if (path === '/dismissals?queue=placement') return [];
      if (path === '/dismissals') return opts?.body;
      throw new Error('unexpected ' + path);
    });
  };

  it('dismisses a pattern, showing what it hides as it is typed', async () => {
    const { host, api } = setup();
    render(<Proposals host={host} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Dismiss a pattern…' }));
    fireEvent.change(screen.getByLabelText('Pattern'), { target: { value: 'ab' } });
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss the pattern' }));
    expect(screen.getByText(/Use \*/)).toBeTruthy();
    expect(api).not.toHaveBeenCalledWith('/dismissals', expect.anything());
    fireEvent.change(screen.getByLabelText('Pattern'), { target: { value: 'Microsoft Defender*' } });
    expect(screen.getByText('Hides 2 services listed now.')).toBeTruthy();
    fireEvent.change(screen.getByLabelText(/Note/), { target: { value: 'part of Windows' } });
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss the pattern' }));
    await vi.waitFor(() => expect(api).toHaveBeenCalledWith('/dismissals', { method: 'POST', body: {
      queue: 'placement', key: 'application/Microsoft Defender*', ci_id: undefined, note: 'part of Windows', source: 'ui' } }));
  });

  it('dismisses the ticked ones everywhere at once', async () => {
    const { host, api } = setup();
    render(<Proposals host={host} />);
    fireEvent.click(await screen.findByRole('checkbox', { name: 'Select Microsoft Defender Core Service' }));
    fireEvent.click(screen.getByRole('checkbox', { name: 'Select Microsoft Update Health Service' }));
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss 2 everywhere' }));
    await vi.waitFor(() => expect(screen.getByRole('status').textContent).toContain('Dismissed 2 services everywhere.'));
    for (const key of ['application/mdcoresvc', 'application/uhssvc']) {
      expect(api).toHaveBeenCalledWith('/dismissals', { method: 'POST', body: { queue: 'placement', key, ci_id: undefined, note: undefined, source: 'ui' } });
    }
    expect(api).not.toHaveBeenCalledWith('/dismissals', { method: 'POST', body: expect.objectContaining({ key: 'application/windefend' }) });
  });
});
