// SPDX-License-Identifier: AGPL-3.0-only

// People (#/people?status=&q=&sel=): who has signed in, what may they do
// now, and is it still right? Signs one out everywhere, or shuts them out.
// Needs the admin scope (GET /api/users). People are not added here: the
// sign-in provider decides who may come in and with which role.
import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { Explorer, type Column } from '../Explorer';
import { Dash, Segmented, Time } from '../format';
import { replaceParams, type Host } from '../host';
import { FilterBar, History, countText, useFilter } from '../ipam/parts';
import { ErrorBox, Head, StatusBadge } from '../ui/parts';

export interface Person {
  id: string;
  issuer: string;
  handle: string;
  display_name: string;
  email: string;
  disabled: boolean;
  last_sign_in_at?: string;
  created_at: string;
  sessions: number; // open ones
  sessions_end_at?: string;
  role?: string; // of the strongest open session
}

type Status = 'active' | 'disabled' | 'any';
const STATUSES: [Status, string][] = [['active', 'active'], ['disabled', 'disabled'], ['any', 'any']];
const ROLES: Record<string, string> = { reader: 'Reader', editor: 'Editor', admin: 'Administrator' };
const UI_SOURCE = 'ui';

const nameOf = (p: Person) => p.display_name || p.handle;
const statusOf = (p: Person): Status => (p.disabled ? 'disabled' : 'active');
const haystack = (p: Person) => [p.display_name, p.handle, p.email].join('\n');
const sessionsText = (n: number) => n + (n === 1 ? ' open session' : ' open sessions');
// The tokens a person made: they outlive the person's access.
const tokensHref = (p: Person) => '#/audit?' + new URLSearchParams({ entity: 'api_token', op: 'create', actor: 'user:' + p.handle });

export function People({ host }: { host: Host }) {
  const [data, setData] = useState<{ people: Person[]; me: string } | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [status, setStatus] = useState<Status>(() => {
    const s = host.query.get('status');
    return STATUSES.some(([x]) => x === s) ? (s as Status) : 'any';
  });
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    document.title = 'People · ngcdb';
    Promise.all([host.api<Person[]>('/users'), host.api<{ id: string }>('/me')])
      .then(([people, me]) => setData({ people, me: me.id }), setError);
  }, [host]);
  useEffect(() => {
    if (data) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
  }, [data]);

  const rows = useMemo(() => (data?.people || []).filter((p) => status === 'any' || statusOf(p) === status), [data, status]);
  const f = useFilter(host, rows, haystack);

  if (error) return <ErrorBox error={error} />;
  if (!data) return <p className="loading" role="status">Loading people…</p>;

  const act = async (p: Person, ask: { title: string; body: string; confirmLabel: string; danger?: boolean }, call: () => Promise<unknown>, done: string) => {
    if (!(await host.ask(ask))) return;
    setBusy(true);
    try {
      await call();
    } catch (e) {
      setBusy(false);
      await host.ask({ title: 'That didn\'t work', body: (e as Error).message, confirmLabel: '' });
      return;
    }
    setBusy(false);
    const q = new URLSearchParams();
    if (status !== 'any') q.set('status', status);
    if (f.value.trim()) q.set('q', f.value.trim());
    q.set('sel', p.id);
    host.go('#/people?' + q, done);
  };
  const setDisabled = (p: Person, disabled: boolean) => act(p, disabled ? {
    title: 'Disable ' + nameOf(p) + '?',
    body: 'They are signed out everywhere at once and can\'t sign in again until someone enables them. API tokens they hold keep working: revoke those on the Tokens page.',
    confirmLabel: 'Disable',
    danger: true,
  } : {
    title: 'Enable ' + nameOf(p) + '?',
    body: 'They can sign in again, with the role the sign-in provider gives them.',
    confirmLabel: 'Enable',
  }, () => host.api('/users/' + p.id, { method: 'PATCH', body: { disabled, source: UI_SOURCE } }), (disabled ? 'Disabled ' : 'Enabled ') + nameOf(p) + '.');
  const signOut = (p: Person) => act(p, {
    title: 'Sign ' + nameOf(p) + ' out everywhere?',
    body: (p.id === data.me ? 'That includes this browser. ' : '') + 'Their ' + sessionsText(p.sessions) + ' end' + (p.sessions === 1 ? 's' : '')
      + ' at once. They can sign in again, with the role the sign-in provider gives them then.',
    confirmLabel: 'Sign out',
    danger: true,
  }, () => host.api('/users/' + p.id + '/sessions?source=' + UI_SOURCE, { method: 'DELETE' }), 'Signed ' + nameOf(p) + ' out.');

  const columns: Column<Person>[] = [
    { label: 'Name', cell: (p) => <>{nameOf(p)}{p.id === data.me ? <span className="muted"> (you)</span> : null}<div className="sub mono">{p.handle}</div></> },
    { label: 'Status', className: 'r-col-status', cell: (p) => <StatusBadge status={statusOf(p)} /> },
    { label: 'Signed in as', cell: (p) => (p.sessions ? ROLES[p.role || ''] || 'yes' : <Dash />) },
    { label: 'Last sign-in', cell: (p) => (p.last_sign_in_at ? <Time iso={p.last_sign_in_at} rel /> : <span className="muted">never</span>) },
  ];

  return (
    <div className="r-page r-ipam r-people">
      <Head title="People" sub="Who has signed in. Who may, and with which role, is set at the sign-in provider" />
      {data.people.length ? (
        <>
          <div className="filters">
            <Segmented<Status> legend="Status" name="f-person-status" options={STATUSES} value={status}
              onChange={(s) => { setStatus(s); replaceParams({ status: s === 'any' ? '' : s, sel: '' }); }} />
          </div>
          <FilterBar value={f.value} onChange={f.setValue} label="people" count={countText(f.shown.length, rows.length, 'person', 'people', f.filtering)} />
          <Explorer
            key={status}
            host={host}
            caption="People"
            rows={f.shown}
            columns={columns}
            rowKey={(p) => p.id}
            preview={(p) => (
              <Preview host={host} p={p} me={p.id === data.me} busy={busy}
                onSignOut={() => signOut(p)} onDisable={(d) => setDisabled(p, d)} />
            )}
            selected={host.query.get('sel') || ''}
          />
        </>
      ) : <p className="r-empty">Nobody has signed in yet. People appear here after their first sign-in; those who use an API token are on the <a href="#/tokens">Tokens</a> page.</p>}
    </div>
  );
}

function Preview({ host, p, me, busy, onSignOut, onDisable }: {
  host: Host;
  p: Person;
  me: boolean;
  busy: boolean;
  onSignOut(): void;
  onDisable(disabled: boolean): void;
}) {
  const facts: [string, ReactNode][] = [
    ['Email', p.email || null],
    ['In the audit log', <a className="mono" href={'#/audit?' + new URLSearchParams({ actor: 'user:' + p.handle })}>user:{p.handle}</a>],
    ['Signed in', p.sessions ? <>{sessionsText(p.sessions)}{p.sessions_end_at ? <>, until <Time iso={p.sessions_end_at} /></> : null}</> : 'no'],
    ['Role', p.sessions ? ROLES[p.role || ''] || null : null],
    ['Last sign-in', p.last_sign_in_at ? <Time iso={p.last_sign_in_at} rel /> : 'never'],
    ['First sign-in', <Time iso={p.created_at} />],
    ['Provider', <span className="mono">{p.issuer}</span>],
  ];
  return (
    <div className="r-pv" key={p.id}>
      <h2 className="r-pv-name">{nameOf(p)}</h2>
      <div className="r-pv-sub">
        <StatusBadge status={statusOf(p)} />
        <span className="r-spacer" />
        {p.sessions ? <button type="button" className="btn btn-small" disabled={busy} onClick={onSignOut}>Sign out everywhere</button> : null}
        {p.disabled ? <button type="button" className="btn btn-small" disabled={busy} onClick={() => onDisable(false)}>Enable</button> : null}
        {!p.disabled && !me ? <button type="button" className="btn btn-small btn-danger" disabled={busy} onClick={() => onDisable(true)}>Disable</button> : null}
      </div>
      <dl className="kv">
        {facts.filter(([, x]) => x !== null).map(([k, x]) => [<dt key={k + ':k'}>{k}</dt>, <dd key={k + ':v'}>{x}</dd>])}
      </dl>
      <p className="muted">
        API tokens aren&apos;t tied to a person, so disabling someone doesn&apos;t stop the ones they hold.
        See <a href={tokensHref(p)}>the tokens they made</a>, and revoke what is theirs on the <a href="#/tokens">Tokens</a> page.
      </p>
      <History host={host} path={'/users/' + p.id} />
    </div>
  );
}
