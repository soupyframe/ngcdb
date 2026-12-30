// SPDX-License-Identifier: AGPL-3.0-only

// API tokens (#/tokens?status=&access=&q=&sel=): which tokens can reach
// this server, what may each do, and is it still used? Revokes one, or the
// ticked ones. Needs a token with the admin scope (GET /api/tokens).
import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { Explorer, type Column } from '../Explorer';
import { Dash, Segmented, Time, scalarText } from '../format';
import { replaceParams, type Host } from '../host';
import { FilterBar, History, countText, useFilter } from '../ipam/parts';
import { typeLabel, type CIType } from '../schema';
import { ErrorBox, Head, StatusBadge } from '../ui/parts';
import {
  ACCESS, UI_SOURCE, accessLabel, accessOf, grantText, scopeText, sourcesOf, statusOf,
  type Access, type Grant, type Status, type Token,
} from './model';

type StatusFilter = Status | 'any';
const STATUSES: [StatusFilter, string][] = [['active', 'active'], ['expired', 'expired'], ['revoked', 'revoked'], ['any', 'any']];
const NAMED = 10; // tokens or problems named in a dialog

const haystack = (t: Token) => [t.name, accessLabel(t), grantText(t.grant)].join('\n');

function more(list: string[], sep: string): string {
  return list.slice(0, NAMED).join(sep) + (list.length > NAMED ? sep + 'and ' + (list.length - NAMED) + ' more' : '');
}

export function Tokens({ host }: { host: Host }) {
  const [data, setData] = useState<{ tokens: Token[]; me: Token; types: Map<string, CIType> } | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [status, setStatus] = useState<StatusFilter>(() => {
    const s = host.query.get('status');
    return STATUSES.some(([x]) => x === s) ? (s as StatusFilter) : 'active';
  });
  const [access, setAccess] = useState<Access | ''>(() => {
    const a = host.query.get('access');
    return ACCESS.some((x) => x.id === a) ? (a as Access) : '';
  });
  const [ticked, setTicked] = useState<Set<string>>(new Set());
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    document.title = 'Tokens · ngcdb';
    Promise.all([
      host.api<Token[]>('/tokens?revoked=true'),
      host.api<Token>('/me'),
      host.api<CIType[]>('/types').catch(() => [] as CIType[]),
    ]).then(([tokens, me, types]) => setData({ tokens, me, types: new Map(types.map((t) => [t.name, t])) }), setError);
  }, [host]);
  useEffect(() => {
    if (data) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
  }, [data]);

  const rows = useMemo(
    () => (data?.tokens || []).filter((t) => (status === 'any' || statusOf(t) === status) && (!access || accessOf(t) === access)),
    [data, status, access],
  );
  const f = useFilter(host, rows, haystack);

  if (error) return <ErrorBox error={error} />;
  if (!data) return <p className="loading" role="status">Loading tokens…</p>;

  // Only what the list shows can be revoked: a ticked row that a filter
  // hides is left alone.
  const revocable = f.shown.filter((t) => !t.revoked_at);
  const chosen = revocable.filter((t) => ticked.has(t.id));

  const revoke = async (toks: Token[]) => {
    const one = toks.length === 1 ? toks[0] : null;
    const mine = toks.some((t) => t.id === data.me.id);
    const ok = await host.ask({
      title: one ? 'Revoke the token ' + one.name + '?' : 'Revoke ' + toks.length + ' tokens?',
      body: [
        one ? '' : more(toks.map((t) => t.name), ', ') + '.',
        'Whatever uses ' + (one ? 'it' : 'them') + ' stops working at once, and this can\'t be undone.',
        mine ? 'You are signed in with ' + (one ? 'this token' : 'one of them') + ', so you will be signed out.' : '',
      ].filter(Boolean).join(' '),
      confirmLabel: one ? 'Revoke token' : 'Revoke ' + toks.length + ' tokens',
      danger: true,
    });
    if (!ok) return;
    setBusy(true);
    // The token in use goes last, so the others can still be revoked.
    const order = [...toks].sort((a, b) => Number(a.id === data.me.id) - Number(b.id === data.me.id));
    const failed: string[] = [];
    for (const t of order) {
      try {
        await host.api('/tokens/' + t.id + '?source=' + UI_SOURCE, { method: 'DELETE' });
      } catch (e) {
        failed.push(t.name + ': ' + (e as Error).message);
      }
    }
    setBusy(false);
    const done = toks.length - failed.length;
    if (failed.length) {
      await host.ask({ title: one ? 'Could not revoke the token' : failed.length + ' of ' + toks.length + ' not revoked', body: more(failed, '; '), confirmLabel: '' });
    }
    if (!done) return;
    const q = new URLSearchParams();
    if (status !== 'active') q.set('status', status);
    if (access) q.set('access', access);
    if (f.value.trim()) q.set('q', f.value.trim());
    host.go('#/tokens' + (q.size ? '?' + q : ''), one ? 'Revoked ' + one.name + '.' : 'Revoked ' + done + (done === 1 ? ' token.' : ' tokens.'));
  };

  const tick = (id: string, on: boolean) => setTicked((s) => {
    const n = new Set(s);
    if (on) n.add(id); else n.delete(id);
    return n;
  });

  const columns: Column<Token>[] = [
    { label: 'Name', cell: (t) => <><span className="mono">{t.name}</span>{t.id === data.me.id ? <span className="muted"> (you)</span> : null}</> },
    { label: 'Status', className: 'r-col-status', cell: (t) => <StatusBadge status={statusOf(t)} /> },
    { label: 'Access', cell: (t) => <>{accessLabel(t)}{t.grant ? <div className="sub">{scopeText(t.grant) || sourcesOf(t.grant).join(', ')}</div> : null}</> },
    { label: 'Last used', cell: (t) => (t.last_used_at ? <Time iso={t.last_used_at} rel /> : <span className="muted">never</span>) },
    { label: 'Expires', cell: (t) => (t.expires_at ? <Time iso={t.expires_at} rel /> : <Dash />) },
    {
      label: 'Select',
      className: 'r-col-tick',
      cell: (t) => (t.revoked_at ? null : (
        <input type="checkbox" aria-label={'Select ' + t.name} checked={ticked.has(t.id)} onChange={(e) => tick(t.id, e.target.checked)} />
      )),
    },
  ];

  return (
    <div className="r-page r-ipam r-tokens">
      <Head title="Tokens" sub="API tokens of people, collectors and hosts" primary={<a className="btn btn-primary" href="#/tokens/new">New token</a>} />
      <div className="filters">
        <Segmented<StatusFilter> legend="Status" name="f-token-status" options={STATUSES} value={status}
          onChange={(s) => { setStatus(s); replaceParams({ status: s === 'active' ? '' : s, sel: '' }); }} />
        <div className="field">
          <label htmlFor="f-access">Access</label>
          <select id="f-access" value={access} onChange={(e) => {
            const a = e.target.value as Access | '';
            setAccess(a);
            replaceParams({ access: a, sel: '' });
          }}>
            <option value="">any</option>
            {ACCESS.map((a) => <option key={a.id} value={a.id}>{a.label}</option>)}
          </select>
        </div>
      </div>
      <FilterBar value={f.value} onChange={f.setValue} label="tokens" count={countText(f.shown.length, rows.length, 'token', 'tokens', f.filtering)} />
      {chosen.length ? (
        <div className="r-actions r-tokens-bulk">
          <button type="button" className="btn btn-small btn-danger" disabled={busy} onClick={() => revoke(chosen)}>
            {busy ? 'Revoking…' : 'Revoke ' + chosen.length + ' selected'}
          </button>
          {chosen.length < revocable.length ? (
            <button type="button" className="btn btn-small" onClick={() => setTicked(new Set(revocable.map((t) => t.id)))}>Select all {revocable.length} listed</button>
          ) : null}
          <button type="button" className="btn btn-small" onClick={() => setTicked(new Set())}>Clear selection</button>
        </div>
      ) : null}
      <Explorer
        key={status + access}
        host={host}
        caption="Tokens"
        rows={f.shown}
        columns={columns}
        rowKey={(t) => t.id}
        preview={(t) => <Preview host={host} t={t} types={data.types} busy={busy} onRevoke={() => revoke([t])} />}
        selected={host.query.get('sel') || ''}
      />
    </div>
  );
}

// showToken reads a stored diff value as text: a grant is an object.
function showToken(field: string, v: unknown): string {
  if (field === 'grant' && v && typeof v === 'object') return grantText(v as Grant);
  return scalarText(v);
}

function Preview({ host, t, types, busy, onRevoke }: {
  host: Host;
  t: Token;
  types: Map<string, CIType>;
  busy: boolean;
  onRevoke(): void;
}) {
  const facts: [string, ReactNode][] = [
    ['Access', accessLabel(t)],
    [t.grant?.more_sources?.length ? 'Sources' : 'Source', t.grant ? <span className="mono">{sourcesOf(t.grant).join(', ')}</span> : null],
    ['Scope', scopeText(t.grant) ? <span className="mono">{scopeText(t.grant)}</span> : null],
    ['Item types', t.grant?.types?.length ? t.grant.types.map((x) => typeLabel(types.get(x), x)).join(', ') : null],
    ['Created', <Time iso={t.created_at} />],
    ['Last used', t.last_used_at ? <Time iso={t.last_used_at} rel /> : 'never'],
    ['Expires', t.expires_at ? <Time iso={t.expires_at} /> : 'never'],
    ['Revoked', t.revoked_at ? <Time iso={t.revoked_at} /> : null],
  ];
  return (
    <div className="r-pv" key={t.id}>
      <h2 className="r-pv-name mono">{t.name}</h2>
      <div className="r-pv-sub">
        <StatusBadge status={statusOf(t)} />
        <span className="r-spacer" />
        {t.revoked_at ? null : <button type="button" className="btn btn-small btn-danger" disabled={busy} onClick={onRevoke}>Revoke</button>}
      </div>
      <dl className="kv">
        {facts.filter(([, x]) => x !== null).map(([k, x]) => [<dt key={k + ':k'}>{k}</dt>, <dd key={k + ':v'}>{x}</dd>])}
      </dl>
      <History host={host} path={'/tokens/' + t.id} show={showToken} />
    </div>
  );
}
