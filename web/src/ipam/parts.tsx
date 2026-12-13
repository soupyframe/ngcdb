// SPDX-License-Identifier: AGPL-3.0-only

// Pieces the IPAM pages share: the list filter, a prefix list, what
// GET /api/resolve knows about one address, an entity's history (loaded
// when opened), deleting a record, prefix, range or VLAN, and a CI chooser for
// the record form.
import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { Time, actorText, scalarText } from '../format';
import { replaceParams, type Host } from '../host';
import { Count, ErrorBox, StatusBadge } from '../ui/parts';
import type { CI, Change } from '../ci/model';
import {
  UI_SOURCE, hostOf, rangeText, viaText, vlanText,
  type AddressRecord, type IPRange, type IPUser, type Prefix, type Resolved, type VLAN,
} from './model';

// useLoad runs load once per key and keeps the latest answer.
export function useLoad<T>(load: () => Promise<T>, key: string): { data: T | null; error: unknown } {
  const [state, setState] = useState<{ key: string; data: T | null; error: unknown }>({ key, data: null, error: null });
  useEffect(() => {
    let live = true;
    load().then((d) => { if (live) setState({ key, data: d, error: null }); }, (e) => { if (live) setState({ key, data: null, error: e }); });
    return () => { live = false; };
    // load is a new closure on every render; key says when it changes.
  }, [key]);
  return state.key === key ? state : { data: null, error: null };
}

// useNames is the shell's CI snapshot by id, for CI names instead of ids.
export function useNames(host: Host): Map<string, CI> | null {
  const [names, setNames] = useState<Map<string, CI> | null>(null);
  useEffect(() => {
    let live = true;
    host.cis<CI>().then((all) => { if (live) setNames(new Map(all.cis.map((c) => [c.id, c]))); }, () => { if (live) setNames(new Map()); });
    return () => { live = false; };
  }, [host]);
  return names;
}

// useFilter is the list's text filter, kept in the URL (q) without a
// history entry; it narrows after a pause in typing.
export function useFilter<R>(host: Host, rows: R[], text: (r: R) => string) {
  const [value, setValue] = useState(() => host.query.get('q') || '');
  const [needle, setNeedle] = useState(value.trim().toLowerCase());
  useEffect(() => {
    const t = setTimeout(() => {
      setNeedle(value.trim().toLowerCase());
      replaceParams({ q: value.trim() });
    }, 120);
    return () => clearTimeout(t);
  }, [value]);
  const shown = useMemo(() => (needle ? rows.filter((r) => text(r).toLowerCase().includes(needle)) : rows), [rows, needle, text]);
  return { value, setValue, shown, filtering: !!needle };
}

export function FilterBar({ value, onChange, count, label }: { value: string; onChange(v: string): void; count: string; label: string }) {
  return (
    <>
      <div className="filters" role="search">
        <div className="field grow">
          <label htmlFor="f-q">Filter</label>
          <input id="f-q" type="search" placeholder={'Filter ' + label} autoComplete="off" value={value}
            aria-describedby="list-count" onChange={(e) => onChange(e.target.value)} />
        </div>
      </div>
      <p className="muted" role="status" id="list-count">{count}</p>
    </>
  );
}

// countText is "3 prefixes" or "1 of 3 prefixes match".
export function countText(shown: number, all: number, one: string, many: string, filtering: boolean): string {
  if (filtering) return shown + ' of ' + all + ' ' + (all === 1 ? one : many) + ' match';
  return all + ' ' + (all === 1 ? one : many);
}

export function PrefixList({ prefixes, empty }: { prefixes: Prefix[]; empty: string }) {
  if (!prefixes.length) return <p className="r-empty">{empty}</p>;
  return (
    <ul className="pv-list">
      {prefixes.map((p) => (
        <li key={p.id}>
          <a className="mono" href={'#/ipam/prefixes?sel=' + p.id}>{p.prefix}</a>{' '}
          {p.status !== 'active' ? <StatusBadge status={p.status} /> : null}
          {p.description ? <span className="muted"> {p.description}</span> : null}
        </li>
      ))}
    </ul>
  );
}

export function CIName({ id, names }: { id: string; names: Map<string, CI> | null }) {
  const c = names?.get(id);
  return <a href={'#/cis/' + id}>{c ? c.name : 'its CI'}</a>;
}

function Users({ cis }: { cis: IPUser[] }) {
  return (
    <ul className="pv-list">
      {cis.map((u) => (
        <li key={u.id}>
          <a href={'#/cis/' + u.id}>{u.name}</a> <span className="muted">{u.type}</span>
          {u.status !== 'active' ? <> <StatusBadge status={u.status} /></> : null}
          {(u.via || []).length ? <div className="r-sub">via {u.via!.map(viaText).join('; ')}</div> : null}
        </li>
      ))}
    </ul>
  );
}

// deleteRecord asks, then deletes an address record; its last state stays
// in the change log.
export async function deleteRecord(host: Host, r: AddressRecord): Promise<void> {
  const ok = await host.ask({
    title: 'Delete the address record for ' + hostOf(r.address) + '?',
    body: 'The address becomes free unless a CI still reports it. The change log keeps the record\'s last state.',
    confirmLabel: 'Delete record',
    danger: true,
  });
  if (!ok) return;
  try {
    await host.api('/ip-addresses/' + r.id + '?source=' + UI_SOURCE, { method: 'DELETE' });
  } catch (e) {
    await host.ask({ title: 'Could not delete the record', body: (e as Error).message, confirmLabel: '' }); // '': just OK
    return;
  }
  host.go('#/ipam/addresses', 'Deleted the record for ' + hostOf(r.address) + '.');
}

// deletePrefix asks, then deletes a prefix; its last state stays in the
// change log. Address records and CIs in it are left alone.
export async function deletePrefix(host: Host, p: Prefix): Promise<void> {
  const ok = await host.ask({
    title: 'Delete the prefix ' + p.prefix + '?',
    body: "Address records and CIs using its addresses are left alone; a parent prefix takes them over. The change log keeps the prefix's last state.",
    confirmLabel: 'Delete prefix',
    danger: true,
  });
  if (!ok) return;
  try {
    await host.api('/prefixes/' + p.id + '?source=' + UI_SOURCE, { method: 'DELETE' });
  } catch (e) {
    await host.ask({ title: 'Could not delete the prefix', body: (e as Error).message, confirmLabel: '' });
    return;
  }
  host.go('#/ipam/prefixes', 'Deleted ' + p.prefix + '.');
}

// deleteRange asks, then deletes a range; its last state stays in the
// change log. Address records inside it are left alone.
export async function deleteRange(host: Host, r: IPRange): Promise<void> {
  const ok = await host.ask({
    title: 'Delete the range ' + rangeText(r) + '?',
    body: "Its addresses can be handed out again. Address records inside it are left alone; the change log keeps the range's last state.",
    confirmLabel: 'Delete range',
    danger: true,
  });
  if (!ok) return;
  try {
    await host.api('/ip-ranges/' + r.id + '?source=' + UI_SOURCE, { method: 'DELETE' });
  } catch (e) {
    await host.ask({ title: 'Could not delete the range', body: (e as Error).message, confirmLabel: '' });
    return;
  }
  host.go('#/ipam/ranges', 'Deleted the range ' + rangeText(r) + '.');
}

// deleteVLAN asks, then deletes a VLAN; the server refuses while a prefix
// is on it.
export async function deleteVLAN(host: Host, v: VLAN, prefixes: number): Promise<void> {
  if (prefixes > 0) {
    await host.ask({
      title: 'VLAN ' + v.vid + ' still carries ' + prefixes + (prefixes === 1 ? ' prefix' : ' prefixes'),
      body: 'Move ' + (prefixes === 1 ? 'it' : 'them') + ' to another VLAN, or to none, before deleting the VLAN.',
      confirmLabel: '',
    });
    return;
  }
  const ok = await host.ask({
    title: 'Delete VLAN ' + v.vid + ' ' + v.name + '?',
    body: "The change log keeps the VLAN's last state.",
    confirmLabel: 'Delete VLAN',
    danger: true,
  });
  if (!ok) return;
  try {
    await host.api('/vlans/' + v.id + '?source=' + UI_SOURCE, { method: 'DELETE' });
  } catch (e) {
    await host.ask({ title: 'Could not delete the VLAN', body: (e as Error).message, confirmLabel: '' });
    return;
  }
  host.go('#/ipam/vlans', 'Deleted VLAN ' + v.vid + '.');
}

// RecordKV is an address record's values; the address itself is the
// heading it sits under.
export function RecordKV({ rec, names }: { rec: AddressRecord; names: Map<string, CI> | null }) {
  const pairs: [string, ReactNode][] = [
    ['Status', <StatusBadge status={rec.status} />],
    ['DNS name', rec.dns_name ? <span className="mono">{rec.dns_name}</span> : null],
    ['CI', rec.ci_id ? <CIName id={rec.ci_id} names={names} /> : null],
    ['Description', rec.description || null],
    ['Updated', <Time iso={rec.updated_at} rel />],
  ];
  return (
    <dl className="kv">
      {pairs.filter(([, v]) => v !== null).map(([k, v]) => [<dt key={k + ':k'}>{k}</dt>, <dd key={k + ':v'}>{v}</dd>])}
    </dl>
  );
}

// ResolveView is GET /api/resolve?ip=: who uses the address, its record,
// and the prefixes (most specific first) and VLAN it sits in. withRecord
// false leaves the record out (the address list's preview shows it first).
export function ResolveView({ host, res, names, withRecord = true }: {
  host: Host;
  res: Resolved;
  names: Map<string, CI> | null;
  withRecord?: boolean;
}) {
  const cis = res.cis || [];
  const prefixes = res.prefixes || [];
  return (
    <>
      <h3 className="r-pv-h">Used by{cis.length ? <Count n={cis.length} /> : null}</h3>
      {cis.length ? <Users cis={cis} /> : <p className="r-empty">No CI has this address.</p>}
      {withRecord ? (
        <>
          <h3 className="r-pv-h">Address record</h3>
          {res.address ? (
            <>
              <RecordKV rec={res.address} names={names} />
              <div className="r-actions">
                <a className="btn btn-small" href={'#/ipam/addresses/' + res.address.id + '/edit'}>Edit record</a>
                <a className="btn btn-small" href={'#/ipam/addresses?sel=' + res.address.id}>In the record list</a>
                <span className="r-spacer" />
                <button type="button" className="btn btn-small btn-danger" onClick={() => deleteRecord(host, res.address!)}>Delete record</button>
              </div>
            </>
          ) : (
            <>
              <p className="r-empty">No record: not reserved or assigned in IPAM.</p>
              <div className="r-actions">
                <a className="btn btn-small" href={'#/ipam/addresses/new?' + new URLSearchParams({ address: res.ip })}>Create a record</a>
              </div>
            </>
          )}
        </>
      ) : null}
      <h3 className="r-pv-h">Prefixes</h3>
      <PrefixList prefixes={prefixes} empty="In no known prefix." />
      {res.vlan ? (
        <>
          <h3 className="r-pv-h">VLAN</h3>
          <p><a href={'#/ipam/vlans?sel=' + res.vlan.id}>{vlanText(res.vlan)}</a></p>
        </>
      ) : null}
    </>
  );
}

const blank = (v: unknown) => v === undefined || v === null || v === '';
const OP: Record<string, string> = { create: 'Created', update: 'Changed', delete: 'Deleted' };
const FIELD: Record<string, string> = { ci_id: 'CI', vlan_id: 'VLAN', dns_name: 'DNS name', vid: 'VID' };

// History is an IPAM entity's change_log (GET /api/<kind>/{id}/history),
// folded until opened (level 2); show turns a stored value into text (a
// CI id into its name).
export function History({ host, path, show }: { host: Host; path: string; show?: (field: string, v: unknown) => string }) {
  const [open, setOpen] = useState(false);
  return (
    <details className="fold r-ipam-history" onToggle={(e) => setOpen((e.target as HTMLDetailsElement).open)}>
      <summary>History</summary>
      {open ? <HistoryBody host={host} path={path} show={show} /> : null}
    </details>
  );
}

function HistoryBody({ host, path, show }: { host: Host; path: string; show?: (field: string, v: unknown) => string }) {
  const { data, error } = useLoad(() => host.api<Change[]>(path + '/history?limit=100'), path);
  if (error) return <ErrorBox error={error} />;
  if (!data) return <p className="muted">Loading history…</p>;
  if (!data.length) return <p className="r-empty">No changes recorded.</p>;
  const text = (f: string, v: unknown) => (show ? show(f, v) : scalarText(v));
  return (
    <ol className="r-timeline">
      {[...data].sort((a, b) => b.id - a.id).map((c) => (
        <li key={c.id} className="r-ipam-change">
          <div className="r-row">
            <strong>{OP[c.op] || c.op}</strong>
            <Time iso={c.at} rel />
            <span className="r-sub">by {actorText(c.actor)} through {c.source}</span>
          </div>
          {c.diff.length ? (
            <table className="r-diff-table">
              <tbody>
                {c.diff.filter((d) => !blank(d.old) || !blank(d.new)).map((d, i) => (
                  <tr key={i}>
                    <th scope="row">{FIELD[d.field] || d.field.replace(/_/g, ' ')}</th>
                    <td>{!blank(d.old) ? <span className="diff-old">{text(d.field, d.old)}</span> : null}</td>
                    <td>{!blank(d.new) ? <span className="diff-new">{text(d.field, d.new)}</span> : null}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : null}
        </li>
      ))}
    </ol>
  );
}

// showIPAM reads ids in an IPAM diff as names: ci_id as the CI's name,
// vlan_id as the VLAN.
export function showIPAM(names: Map<string, CI> | null, vlans?: Map<string, VLAN>) {
  return (field: string, v: unknown): string => {
    if (field === 'ci_id' && typeof v === 'string') return names?.get(v)?.name || 'a CI';
    if (field === 'vlan_id' && typeof v === 'string') return vlanText(vlans?.get(v)) || 'a VLAN';
    if (field === 'address' && typeof v === 'string') return hostOf(v);
    return scalarText(v);
  };
}

// CISelect picks the CI an address is assigned to, or none: a filter box
// over the shell's CI snapshot and a list of the matches (first 500).
export function CISelect({ host, id, value, onChange, error }: {
  host: Host;
  id: string;
  value: string;
  onChange(id: string): void;
  error?: string;
}) {
  const [all, setAll] = useState<CI[] | null>(null);
  const [loadErr, setLoadErr] = useState('');
  const [needle, setNeedle] = useState('');
  useEffect(() => {
    let live = true;
    host.cis<CI>().then(
      (r) => { if (live) setAll([...r.cis].sort((a, b) => a.name.localeCompare(b.name, undefined, { numeric: true }) || a.type.localeCompare(b.type))); },
      (e: Error) => { if (live) setLoadErr(e.message); },
    );
    return () => { live = false; };
  }, [host]);
  const n = needle.trim().toLowerCase();
  const shown = (all || []).filter((c) => !n || c.id === value || (c.name + ' ' + c.type).toLowerCase().includes(n)).slice(0, 500);
  const current = all?.find((c) => c.id === value);
  return (
    <div className="field form-field wide ci-picker">
      <label htmlFor={id + '-filter'}>CI</label>
      <input id={id + '-filter'} type="search" placeholder="Filter by name or type" autoComplete="off" aria-controls={id}
        value={needle} onChange={(e) => setNeedle(e.target.value)} />
      <select id={id} size={6} value={value} aria-label="CI the address is assigned to" aria-describedby={id + '-help'}
        aria-invalid={error ? true : undefined} onChange={(e) => onChange(e.target.value)}>
        <option value="">(no CI)</option>
        {shown.map((c) => <option key={c.id} value={c.id}>{c.name}  ({c.type}{c.status !== 'active' ? ', ' + c.status : ''})</option>)}
      </select>
      <div id={id + '-help'} className="help">
        {loadErr ? 'Could not load CIs: ' + loadErr
          : !all ? 'Loading CIs…'
          : (current ? 'Assigned to ' + current.name + '. ' : 'Not assigned to a CI. ')
            + (n ? shown.length + ' of ' + all.length + ' CIs match' + (shown.length === 500 ? ' (first 500)' : '') + '.' : '')}
      </div>
      {error ? <div className="field-error">{error}</div> : null}
    </div>
  );
}

// resolvePath is GET /api/resolve for one address.
export function resolvePath(ip: string): string {
  return '/resolve?' + new URLSearchParams({ ip: hostOf(ip) });
}
