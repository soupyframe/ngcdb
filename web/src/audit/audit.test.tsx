// SPDX-License-Identifier: AGPL-3.0-only

import { beforeEach, describe, expect, it, vi } from 'vitest';
import { act, fireEvent, render, screen, within } from '@testing-library/react';
import { actorText } from '../format';
import type { Host } from '../host';
import type { Change } from '../ci/model';
import { AuditLog } from './AuditLog';
import { actorsFor, apiQuery, filtersFrom, isoTime, key, localTime, objectHref, objectName, opText, whenOf, type AuditObject, type AuditPage } from './model';

const id = (n: number) => '00000000-0000-4000-8000-00000000000' + n;
const change = (n: number, over: Partial<Change>): Change =>
  ({ id: n, at: '2026-11-25T08:0' + (n % 10) + ':00Z', actor: 'token:alice', source: 'ui', entity: 'ci', entity_id: id(1), op: 'update', ci_ids: [], diff: [], ...over });
const obj = (over: Partial<AuditObject>): AuditObject => ({ entity: 'ci', id: id(1), name: 'app01', gone: false, ...over });

const OBJECTS = [
  obj({ type: 'vm' }),
  obj({ id: id(2), name: 'hv-01', type: 'server' }),
  obj({ entity: 'relationship', id: id(3), name: '', type: 'runs_on', from: id(1), to: id(2), gone: true }),
  obj({ entity: 'policy', id: id(4), name: 'has-env', gone: true }),
  obj({ entity: 'ip_prefix', id: id(5), name: '192.0.2.0/24' }),
  obj({ entity: 'vlan', id: id(6), name: '20 servers', gone: true }),
  obj({ entity: 'session', id: id(7), name: '', gone: true }),
];
const PAGE: AuditPage = {
  changes: [
    change(9, { diff: [{ field: 'attributes.memory_mb', kind: 'intended', source: 'ui', old: 1024, new: 2048 }] }),
    change(8, { actor: 'user:alice', entity: 'relationship', entity_id: id(3), op: 'delete', diff: [{ field: 'from_ci', old: id(1) }, { field: 'to_ci', old: id(2) }] }),
    change(7, { entity: 'policy', entity_id: id(4), op: 'create', diff: [{ field: 'description', new: '' }, { field: 'require', new: ['environment:exists'] }] }),
    change(6, { entity: 'ip_prefix', entity_id: id(5), diff: [{ field: 'vlan_id', old: id(6), new: null }] }),
    change(5, { entity: 'session', entity_id: id(7), diff: [{ field: 'revoked_at', new: '2026-11-25T08:00:00Z' }] }),
  ],
  objects: OBJECTS,
  next: 5,
  hidden: [],
};
const END: AuditPage = { changes: [change(4, { entity_id: id(2), op: 'create' })], objects: [OBJECTS[1]], next: null, hidden: [] };

type Api = (path: string) => Promise<unknown>;

function hostFor(query: string, api: Api) {
  const host = { api: vi.fn(api), id: '', query: new URLSearchParams(query), go: vi.fn(), setActiveList: vi.fn() } as unknown as Host;
  return { host, asked: () => (host.api as unknown as ReturnType<typeof vi.fn>).mock.calls.map((c) => c[0]).filter((p) => p !== '/me') };
}

const serve = (scopes: string[], pages: Record<string, AuditPage>): Api => async (path) => {
  if (path === '/me') return { scopes };
  const p = pages[path];
  if (!p) throw new Error('unexpected ' + path);
  return p;
};
const ADMIN = ['read', 'write', 'admin'];

const rows = () => within(screen.getByRole('table', { name: 'Changes' })).getAllByRole('row').slice(1).map((r) => r.textContent);
const preview = () => within(screen.getByRole('complementary'));

beforeEach(() => {
  location.hash = '#/audit';
  Element.prototype.scrollIntoView = vi.fn();
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
});

describe('model', () => {
  const objects = new Map(OBJECTS.map((o) => [key(o.entity, o.id), o]));

  it('tells a person and a token of one name apart', () => {
    expect(actorText('user:alice')).toBe('alice');
    expect(actorText('token:alice')).toBe('token alice');
    expect(actorText('token:user:alice')).toBe('token user:alice');
    expect(actorText('cli')).toBe('cli');
    expect(actorsFor('alice')).toEqual(['user:alice', 'token:alice']);
    expect(actorsFor(' user:alice ')).toEqual(['user:alice']);
    expect(actorsFor('token:agent:app01')).toEqual(['token:agent:app01']);
    expect(actorsFor('agent:app01')).toEqual(['user:agent:app01', 'token:agent:app01']);
    expect(actorsFor('system')).toEqual(['system']);
    expect(actorsFor('')).toEqual([]);
  });

  it('names and links objects, gone ones without a link', () => {
    expect(objectName(OBJECTS[2], objects)).toBe('app01 runs on hv-01');
    expect(objectName({ ...OBJECTS[2], to: id(9) }, objects)).toBe('app01 runs on a CI');
    expect(objectHref(OBJECTS[0])).toBe('#/cis/' + id(1));
    expect(objectHref(OBJECTS[2])).toBe('#/cis/' + id(1) + '?at=relationships');
    expect(objectHref(OBJECTS[3])).toBe('');
    expect(objectHref({ ...OBJECTS[3], gone: false })).toBe('#/compliance?sel=has-env');
    expect(objectHref(OBJECTS[4])).toBe('#/ipam/prefixes?sel=' + id(5));
    expect(objectHref(obj({ entity: 'api_token' }))).toBe('#/tokens?status=any&sel=' + id(1));
    expect(objectHref(obj({ entity: 'app_user', id: id(1) }))).toBe('#/people?sel=' + id(1));
    expect(objectHref(undefined)).toBe('');
  });

  it('asks for a page as the filters say', () => {
    const f = filtersFrom(new URLSearchParams('entity=ci&entity_id=' + id(1) + '&op=delete&actor=alice&source=ui&since=7d'));
    expect(apiQuery(f, 12)).toBe('/audit-log?entity=ci&entity_id=' + id(1) + '&op=delete&actor=user%3Aalice&actor=token%3Aalice&source=ui&since=7d&before=12');
    expect(apiQuery(filtersFrom(new URLSearchParams('entity=host&op=x&entity_id=1')), null)).toBe('/audit-log');
    expect(whenOf(f)).toBe('7d');
    expect(whenOf({ ...f, since: '2026-11-01T00:00:00Z' })).toBe('between');
    expect(whenOf({ ...f, since: '', until: '2026-11-01T00:00:00Z' })).toBe('between');
  });

  it('reads times in the browser’s zone and back', () => {
    expect(isoTime(localTime('2026-11-01T06:30:00Z'))).toBe('2026-11-01T06:30:00Z');
    expect(localTime('7d')).toBe('');
    expect(isoTime('')).toBe('');
  });

  it('says what happened', () => {
    expect(opText(PAGE.changes[0])).toBe('Changed');
    expect(opText(PAGE.changes[1])).toBe('Deleted');
    expect(opText(PAGE.changes[4])).toBe('Revoked');
  });
});

describe('AuditLog', () => {
  it('lists changes by name, newest first, and shows the diff', async () => {
    const { host } = hostFor('', serve(ADMIN, { '/audit-log': PAGE }));
    render(<AuditLog host={host} />);
    await screen.findByText('5 changes so far');
    const list = rows();
    expect(list[0]).toContain('app01CI, vmChangedmemory MBtoken aliceui');
    expect(list[1]).toContain('app01 runs on hv-01relationshipDeletedaliceui');
    expect(list[2]).toContain('has-envpolicy, since deletedCreated');
    expect(list[4]).toContain('a sessionsessionRevoked');
    expect(preview().getByText('1024').closest('.diff-old')).toBeTruthy();
    expect(preview().getByText('2048').closest('.diff-new')).toBeTruthy();
    expect(preview().getByText('intended')).toBeTruthy();

    // Ids in a diff read as names; a value that is empty isn't drawn.
    fireEvent.click(screen.getByText('192.0.2.0/24').closest('tr')!);
    expect(preview().getByText('20 servers').closest('.diff-old')).toBeTruthy();
    fireEvent.click(screen.getByText('has-env').closest('tr')!);
    expect(preview().getByText('environment:exists')).toBeTruthy();
    expect(preview().queryByText('description')).toBeNull();
    expect(location.hash).toBe('#/audit?sel=7');
  });

  it('goes on to older changes from where the page ended', async () => {
    const { host, asked } = hostFor('', serve(ADMIN, { '/audit-log': PAGE, '/audit-log?before=5': END }));
    render(<AuditLog host={host} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Show older changes' }));
    await screen.findByText('6 changes');
    expect(rows()).toHaveLength(6);
    expect(rows()[5]).toContain('hv-01CI, serverCreated');
    expect(screen.queryByRole('button', { name: 'Show older changes' })).toBeNull();
    expect(asked()).toEqual(['/audit-log', '/audit-log?before=5']);
  });

  it('says how far a search got, and goes on from there', async () => {
    const part: AuditPage = { changes: [], objects: [], next: 300, searched_to: '2026-11-01T08:00:00Z', hidden: [] };
    const { host } = hostFor('actor=user:alice', serve(ADMIN, { '/audit-log?actor=user%3Aalice': part, '/audit-log?actor=user%3Aalice&before=300': END }));
    render(<AuditLog host={host} />);
    expect((await screen.findByText(/Searched back to/)).textContent).toContain('2026');
    expect(screen.queryByText('No change matches these filters.')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Search further back' }));
    await screen.findByText('1 change');
    expect(screen.queryByText(/Searched back to/)).toBeNull();
  });

  it('filters from the preview, in the URL', async () => {
    const { host, asked } = hostFor('', async (path) => (path === '/me' ? { scopes: ADMIN } : path.includes('entity_id') ? END : PAGE));
    render(<AuditLog host={host} />);
    await screen.findByText('5 changes so far');
    fireEvent.click(preview().getByRole('button', { name: 'Only by token alice' }));
    await screen.findByText('5 changes so far');
    expect(asked()[1]).toBe('/audit-log?actor=token%3Aalice');
    expect(new URLSearchParams(location.hash.split('?')[1]).get('actor')).toBe('token:alice');
    fireEvent.click(preview().getByRole('button', { name: 'Only this CI' }));
    await screen.findByText('1 change');
    expect(asked()[2]).toBe('/audit-log?entity=ci&entity_id=' + id(1) + '&actor=token%3Aalice');
    // Another kind of object drops the one chosen.
    fireEvent.change(screen.getByLabelText('What'), { target: { value: 'policy' } });
    await screen.findByText('5 changes so far');
    expect(asked()[3]).toBe('/audit-log?entity=policy&actor=token%3Aalice');
    fireEvent.click(screen.getByRole('button', { name: 'Clear filters' }));
    await screen.findByText('5 changes so far');
    expect(asked()[4]).toBe('/audit-log');
    expect(location.hash).toBe('#/audit');
  });

  it('takes a typed name on Enter, and a window of times', async () => {
    const { host, asked } = hostFor('', async (path) => (path === '/me' ? { scopes: ADMIN } : PAGE));
    render(<AuditLog host={host} />);
    await screen.findByText('5 changes so far');
    const by = screen.getByLabelText('By');
    fireEvent.change(by, { target: { value: 'bob' } });
    expect(asked()).toHaveLength(1);
    fireEvent.keyDown(by, { key: 'Enter' });
    await screen.findByText('5 changes so far');
    expect(asked()[1]).toBe('/audit-log?actor=user%3Abob&actor=token%3Abob');
    fireEvent.click(screen.getByLabelText('between…'));
    const to = screen.getByLabelText('To');
    fireEvent.change(to, { target: { value: '2026-11-20T10:00' } });
    fireEvent.blur(to);
    await screen.findByText('5 changes so far');
    expect(asked()[2]).toBe('/audit-log?actor=user%3Abob&actor=token%3Abob&until=' + encodeURIComponent(isoTime('2026-11-20T10:00')));
    fireEvent.click(screen.getByLabelText('week'));
    await screen.findByText('5 changes so far');
    expect(asked()[3]).toBe('/audit-log?actor=user%3Abob&actor=token%3Abob&since=7d');
    expect(screen.queryByLabelText('To')).toBeNull();
  });

  it('drops an older page that arrives after the filters changed', async () => {
    let arrive: (p: AuditPage) => void = () => {};
    const slow = new Promise<AuditPage>((res) => { arrive = res; });
    const { host } = hostFor('', async (path) => (path === '/me' ? { scopes: ADMIN } : path.includes('before') ? slow : PAGE));
    render(<AuditLog host={host} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Show older changes' }));
    fireEvent.change(screen.getByLabelText('What'), { target: { value: 'ci' } });
    await screen.findByText('5 changes so far');
    await act(async () => arrive(END));
    expect(rows()).toHaveLength(5);
  });

  it('tells a reader what is left out, and offers only what they may ask for', async () => {
    const { host } = hostFor('', serve(['read'], { '/audit-log': { ...PAGE, hidden: ['api_token', 'app_user', 'session'] } }));
    render(<AuditLog host={host} />);
    await screen.findByText(/shown to administrators only/);
    expect(within(screen.getByLabelText('What')).queryByText('Tokens')).toBeNull();
    expect(within(screen.getByLabelText('What')).getByText('Policies')).toBeTruthy();
  });

  it('shows what went wrong, and an empty log', async () => {
    const { host } = hostFor('since=x', async (path) => {
      if (path === '/me') return { scopes: ADMIN };
      throw Object.assign(new Error('422: validation failed'), { details: ['since "x" is not a time'] });
    });
    const { unmount } = render(<AuditLog host={host} />);
    expect((await screen.findByRole('alert')).textContent).toContain('since "x" is not a time');
    unmount();
    render(<AuditLog host={hostFor('op=delete', serve(ADMIN, { '/audit-log?op=delete': { changes: [], objects: [], next: null, hidden: [] } })).host} />);
    await screen.findByText('No change matches these filters.');
  });
});
