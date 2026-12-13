// SPDX-License-Identifier: AGPL-3.0-only

// Prefixes (#/ipam/prefixes?q=&sel=): which prefixes are there, and how
// full is the selected one? The list with how full each is, and a preview
// with its usage, the next free addresses, "Allocate next free address",
// a link to its address map (PrefixMap.tsx),
// its ranges, free child subnets of a chosen size and the addresses in
// use (records, CI attributes, the gateway), with Edit and Delete.
// Prefixes are made here (PrefixForm.tsx): ngcdb is their source of truth.
import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { Explorer, type Column } from '../Explorer';
import { Dash, Time } from '../format';
import type { Host } from '../host';
import { Count, ErrorBox, Head, StatusBadge } from '../ui/parts';
import type { CI } from '../ci/model';
import {
  childBits, hostOf, lastSeen, methodsText, percentText, rangeText, resolveHref, vlanText,
  type Free, type FreePrefixes, type Prefix, type Usage, type VLAN,
} from './model';
import { CIName, FilterBar, History, countText, deletePrefix, showIPAM, useFilter, useNames } from './parts';

const USED_ROWS = 20; // addresses in use listed before "Show all"

export const IPAM_SUB = <>Edited here. <code>ngcdbctl ipam export</code> backs them up as YAML.</>;

export function Prefixes({ host }: { host: Host }) {
  const [data, setData] = useState<{ prefixes: Prefix[]; vlans: VLAN[] } | null>(null);
  const [error, setError] = useState<unknown>(null);
  const names = useNames(host);

  useEffect(() => {
    document.title = 'Prefixes · ngcdb';
    Promise.all([host.api<Prefix[]>('/prefixes'), host.api<VLAN[]>('/vlans')])
      .then(([prefixes, vlans]) => setData({ prefixes: prefixes || [], vlans: vlans || [] }), setError);
  }, [host]);
  useEffect(() => {
    if (data) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
  }, [data]);

  const vlanByID = useMemo(() => new Map((data?.vlans || []).map((v) => [v.id, v])), [data]);
  const rows = data?.prefixes || [];
  const text = useMemo(() => (p: Prefix) => [p.prefix, p.status, p.name, p.site, p.owner, p.gateway, p.description, vlanText(vlanByID.get(p.vlan_id || ''))].join('\n'), [vlanByID]);
  const f = useFilter(host, rows, text);

  if (error) return <ErrorBox error={error} />;
  if (!data) return <p className="loading" role="status">Loading prefixes…</p>;

  // Columns with no value in any row are left out (guide §1.2).
  const columns: Column<Prefix>[] = [
    { label: 'Prefix', cell: (p) => <span className="mono">{p.prefix}</span> },
    { label: 'Status', className: 'r-col-status', cell: (p) => <StatusBadge status={p.status} /> },
  ];
  if (rows.some((p) => p.name)) columns.push({ label: 'Name', cell: (p) => p.name || <Dash /> });
  if (rows.some((p) => p.used_percent !== undefined)) {
    columns.push({
      label: 'Used', className: 'r-col-num',
      cell: (p) => (p.used_percent === undefined ? <Dash /> : <span title="Share in child prefixes, ranges or used addresses">{percentText(p.used_percent)}</span>),
    });
  }
  if (rows.some((p) => p.vlan_id)) columns.push({ label: 'VLAN', cell: (p) => vlanText(vlanByID.get(p.vlan_id || '')) || <Dash /> });
  if (rows.some((p) => p.site)) columns.push({ label: 'Site', cell: (p) => p.site || <Dash /> });
  if (rows.some((p) => p.owner)) columns.push({ label: 'Owner', cell: (p) => p.owner || <Dash /> });
  if (rows.some((p) => p.managed_by)) {
    columns.push({ label: 'Managed by', cell: (p) => (p.managed_by ? <span title="Read-only here: change it at its source">{sourceText(p.managed_by)}</span> : <Dash />) });
  }
  if (rows.some((p) => p.description)) columns.push({ label: 'Description', cell: (p) => p.description || <Dash /> });
  if (rows.some((p) => p.scan || p.seen)) {
    columns.push({
      label: 'Seen', className: 'r-col-num',
      cell: (p) => (p.scan || p.seen ? <span title="Addresses the network sweep saw responding">{p.seen ?? 0}</span> : <Dash />),
    });
  }

  return (
    <div className="r-page r-ipam">
      <Head title="Prefixes" sub={IPAM_SUB} primary={<a className="btn btn-primary" href="#/ipam/prefixes/new">New prefix</a>} />
      {rows.length === 0 ? (
        <p className="r-empty">No prefixes yet. <a href="#/ipam/prefixes/new">Create one</a>, or import YAML with <code>ngcdbctl ipam apply</code>.</p>
      ) : (
        <>
          <FilterBar value={f.value} onChange={f.setValue} label="prefixes" count={countText(f.shown.length, rows.length, 'prefix', 'prefixes', f.filtering)} />
          <Explorer
            host={host}
            caption="Prefixes"
            rows={f.shown}
            columns={columns}
            rowKey={(p) => p.id}
            preview={(p) => <PrefixPreview key={p.id} host={host} p={p} vlan={vlanByID.get(p.vlan_id || '')} vlanByID={vlanByID} names={names} />}
            selected={host.query.get('sel') || ''}
          />
        </>
      )}
    </div>
  );
}

// sourceText names the system a managed prefix comes from.
export function sourceText(source: string): string {
  return source === 'azure' ? 'Azure' : source;
}

function sizeText(n: number): string {
  return n > 1e15 ? n.toExponential(1) : n.toLocaleString();
}

function PrefixPreview({ host, p, vlan, vlanByID, names }: {
  host: Host;
  p: Prefix;
  vlan?: VLAN;
  vlanByID: Map<string, VLAN>;
  names: Map<string, CI> | null;
}) {
  const [usage, setUsage] = useState<{ u: Usage; free: Free | null } | null>(null);
  const [error, setError] = useState('');
  const [allUsed, setAllUsed] = useState(false);

  // While j or k is held the rows passed over are not loaded: wait for a
  // short pause first. Free addresses skip records, CI attributes and
  // child prefixes.
  useEffect(() => {
    let live = true;
    const t = setTimeout(() => {
      Promise.all([
        host.api<Usage>('/prefixes/' + p.id + '/usage'),
        host.api<Free>('/prefixes/' + p.id + '/free?limit=3').catch(() => null),
      ]).then(([u, free]) => { if (live) setUsage({ u, free }); }, (e: Error) => { if (live) setError(e.message); });
    }, 120);
    return () => { live = false; clearTimeout(t); };
  }, [host, p.id]);

  const facts: [string, ReactNode][] = [
    ['Name', p.name || null],
    ['Gateway', p.gateway ? <a className="mono" href={resolveHref(p.gateway)}>{p.gateway}</a> : null],
    ['VLAN', vlan ? <a href={'#/ipam/vlans?sel=' + vlan.id}>{vlanText(vlan)}</a> : null],
    ['Site', p.site || null],
    ['Owner', p.owner || null],
    ['Managed by', p.managed_by ? <>{sourceText(p.managed_by)} <span className="muted">(read-only here)</span></> : null],
    ['Description', p.description || null],
    ['Scanned by', p.scan ? (p.scanner_ci ? <CIName id={p.scanner_ci} names={names} /> : 'a scan token') : null],
    ['Scanned', p.scan ? (p.scanned_at ? <Time iso={p.scanned_at} rel /> : 'not yet') : null],
    ['Updated', <Time iso={p.updated_at} rel />],
  ];

  let body: ReactNode;
  if (error) body = <p className="muted">Could not load usage: {error}</p>;
  else if (!usage) body = <p className="muted">Loading usage…</p>;
  else {
    const { u, free } = usage;
    const size = Number(u.size);
    const pct = u.used_percent ?? (size > 0 ? (100 * u.used) / size : 0);
    const ranges = u.ranges || [];
    const used = u.addresses || [];
    const next = free ? free.addresses || [] : null;
    const canAllocate = !!next && next.length > 0 && p.status === 'active' && !p.managed_by;
    body = (
      <>
        <h3 className="r-pv-h">Usage</h3>
        <progress max={100} value={Math.min(100, pct)} aria-label="Share of the prefix taken" />
        <p className="r-ipam-usage">
          {percentText(pct)} taken by child prefixes, ranges and addresses in use · {u.used} of {sizeText(size)} addresses used
        </p>
        {u.seen ? (
          <p className="r-ipam-usage">
            {u.seen} seen responding by the network sweep
            {u.unknown ? <>, <a href={'#/ipam/unknown?' + new URLSearchParams({ q: p.prefix })}><strong>{u.unknown} with no record and no CI</strong></a></> : null}
          </p>
        ) : null}
        {next ? (
          <dl className="kv">
            <dt>Next free</dt>
            <dd>{next.length ? <span className="mono">{next.join(', ')}</span> : 'none: every usable address is taken, in a range or in a child prefix'}</dd>
          </dl>
        ) : null}
        {canAllocate ? (
          <div className="r-actions">
            <a className="btn btn-small" href={'#/ipam/addresses/new?' + new URLSearchParams({ prefix: p.id })}>Allocate next free address</a>
          </div>
        ) : null}
        <h3 className="r-pv-h">Ranges{ranges.length ? <Count n={ranges.length} /> : null}</h3>
        {ranges.length ? (
          <ul className="pv-list">
            {ranges.map((r) => (
              <li key={r.id}>
                <a className="mono" href={'#/ipam/ranges?sel=' + r.id}>{rangeText(r)}</a>{' '}
                <span className="muted">{[r.status === 'dhcp' ? 'DHCP pool' : r.status, r.name].filter(Boolean).join(' · ')}</span>
              </li>
            ))}
          </ul>
        ) : <p className="r-empty">No DHCP pool or reserved block in this prefix.</p>}
        {p.managed_by ? null : (
          <div className="r-actions">
            <a className="btn btn-small" href={'#/ipam/ranges/new?' + new URLSearchParams({ prefix: p.id })}>New range</a>
          </div>
        )}
        {p.managed_by ? null : <FreeSubnets host={host} p={p} />}
        {used.length ? (
          <>
            <h3 className="r-pv-h">In use<Count n={used.length} /></h3>
            <div className="table-wrap">
              <table className="r-table">
                <thead><tr><th scope="col">Address</th><th scope="col">Used by</th></tr></thead>
                <tbody>
                  {(allUsed ? used : used.slice(0, USED_ROWS)).map((a) => (
                    <tr key={a.address}>
                      <td><a className="mono" href={resolveHref(a.address)}>{hostOf(a.address)}</a></td>
                      <td>
                        {a.gateway ? <span>gateway{(a.cis || []).length ? ', ' : ''}</span> : null}
                        {(a.cis || []).map((c, i) => <span key={c.id}>{i ? ', ' : ''}<a href={'#/cis/' + c.id}>{c.name}</a></span>)}
                        {!a.record && !(a.cis || []).length && a.seen?.length ? <span className="muted">unknown: no record or CI</span> : null}
                        {a.record ? (
                          <div className="r-sub">
                            record: {[a.record.status, a.record.dns_name, a.record.description].filter(Boolean).join(' · ')}
                            {a.record.ci_id && !(a.cis || []).some((c) => c.id === a.record!.ci_id) ? <> · <CIName id={a.record.ci_id} names={names} /></> : null}
                          </div>
                        ) : null}
                        {a.seen?.length ? (
                          <div className="r-sub">responding ({methodsText(a.seen)}), last seen <Time iso={lastSeen(a.seen)} rel /></div>
                        ) : null}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            {!allUsed && used.length > USED_ROWS ? (
              <button type="button" className="link-btn r-unset-toggle" onClick={() => setAllUsed(true)}>Show all {used.length}</button>
            ) : null}
          </>
        ) : null}
      </>
    );
  }

  return (
    <div className="r-pv">
      <h2 className="r-pv-name mono">{p.prefix}</h2>
      <div className="r-pv-sub"><StatusBadge status={p.status} />{p.name ? <> {p.name}</> : null}</div>
      <div className="r-pv-actions">
        {p.managed_by ? null : <a className="btn btn-primary btn-small" href={'#/ipam/prefixes/' + p.id + '/edit'}>Edit</a>}
        <a className="btn btn-small" href={'#/ipam/prefixes/' + p.id + '/map'}>Address map</a>
        <span className="r-spacer" />
        {p.managed_by ? null : <button type="button" className="btn btn-small btn-danger" onClick={() => deletePrefix(host, p)}>Delete</button>}
      </div>
      {p.managed_by ? (
        <p className="muted">{sourceText(p.managed_by)} masters this prefix: ngcdb shows it and counts what it uses, but it is changed in {sourceText(p.managed_by)}.</p>
      ) : null}
      <dl className="kv">
        {facts.filter(([, v]) => v !== null).map(([k, v]) => [<dt key={k + ':k'}>{k}</dt>, <dd key={k + ':v'}>{v}</dd>])}
      </dl>
      {body}
      <History host={host} path={'/prefixes/' + p.id} show={showIPAM(names, vlanByID)} />
    </div>
  );
}

// FreeSubnets finds free child subnets of a chosen length ("a free /26
// in 10.0.0.0/16"): none overlaps a child prefix or a range, or holds an
// address in use. Each links to the new prefix form, filled in.
function FreeSubnets({ host, p }: { host: Host; p: Prefix }) {
  const lengths = childBits(p.prefix);
  const [bits, setBits] = useState(0);
  const [found, setFound] = useState<{ bits: number; prefixes: string[] } | null>(null);
  const [error, setError] = useState('');

  useEffect(() => {
    if (!bits) return;
    let live = true;
    setError('');
    host.api<FreePrefixes>('/prefixes/' + p.id + '/free-prefixes?' + new URLSearchParams({ bits: String(bits), limit: '5' }))
      .then((f) => { if (live) setFound({ bits, prefixes: f.prefixes || [] }); }, (e: Error) => { if (live) setError(e.message); });
    return () => { live = false; };
  }, [host, p.id, bits]);

  if (!lengths.length) return null;
  const newHref = (cidr: string) => '#/ipam/prefixes/new?' + new URLSearchParams({
    cidr, site: p.site, ...(p.vlan_id ? { vlan: p.vlan_id } : {}), ...(p.owner ? { owner: p.owner } : {}),
  });
  return (
    <>
      <h3 className="r-pv-h">Free subnets</h3>
      <div className="field">
        <label htmlFor={'fs-bits-' + p.id}>Find a free</label>{' '}
        <select id={'fs-bits-' + p.id} value={bits || ''} onChange={(e) => setBits(Number(e.target.value))}>
          <option value="">size…</option>
          {lengths.map((b) => <option key={b} value={b}>/{b}</option>)}
        </select>
      </div>
      {error ? <p className="muted">Could not look: {error}</p> : null}
      {found && found.bits === bits ? (
        found.prefixes.length ? (
          <ul className="pv-list" aria-label={'Free /' + bits + ' subnets'}>
            {found.prefixes.map((c) => (
              <li key={c}>
                <span className="mono">{c}</span>{' '}
                {p.status === 'active' ? <a href={newHref(c)} aria-label={'Create ' + c}>Create</a> : null}
              </li>
            ))}
          </ul>
        ) : <p className="muted">No free /{bits}: every block of that size holds a child prefix, a range or an address in use.</p>
      ) : null}
    </>
  );
}
