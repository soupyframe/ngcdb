// SPDX-License-Identifier: AGPL-3.0-only

// Address records (#/ipam/addresses?q=&sel=): which addresses are
// reserved, handed out by DHCP, used by devices that are not CIs or
// assigned with a DNS name, and what else uses the selected one? The list,
// and a preview with the record, what GET /api/resolve finds (the CIs that
// hold the address, its prefixes and VLAN) and its history. Records are
// edited here (AddressForm.tsx). Addresses CIs report are not records;
// Resolve shows both.
import { useEffect, useMemo, useState } from 'react';
import { Explorer, type Column } from '../Explorer';
import { Dash } from '../format';
import type { Host } from '../host';
import { ErrorBox, Head, StatusBadge } from '../ui/parts';
import type { CI } from '../ci/model';
import { hostOf, resolveHref, type AddressRecord, type Resolved } from './model';
import {
  CIName, FilterBar, History, RecordKV, ResolveView, countText, deleteRecord, resolvePath, showIPAM, useFilter, useNames,
} from './parts';

export function Addresses({ host }: { host: Host }) {
  const [records, setRecords] = useState<AddressRecord[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const names = useNames(host);

  useEffect(() => {
    document.title = 'Address records · ngcdb';
    host.api<AddressRecord[]>('/ip-addresses').then((r) => setRecords(r || []), setError);
  }, [host]);
  useEffect(() => {
    if (records) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
  }, [records]);

  const rows = records || [];
  const text = useMemo(() => (r: AddressRecord) => [r.address, r.status, r.dns_name, r.description, r.ci_id ? names?.get(r.ci_id)?.name || '' : ''].join('\n'), [names]);
  const f = useFilter(host, rows, text);

  if (error) return <ErrorBox error={error} />;
  if (!records) return <p className="loading" role="status">Loading address records…</p>;

  const columns: Column<AddressRecord>[] = [
    { label: 'Address', cell: (r) => <a className="mono" href={resolveHref(r.address)}>{hostOf(r.address)}</a> },
    { label: 'Status', className: 'r-col-status', cell: (r) => <StatusBadge status={r.status} /> },
  ];
  if (rows.some((r) => r.dns_name)) columns.push({ label: 'DNS name', cell: (r) => (r.dns_name ? <span className="mono">{r.dns_name}</span> : <Dash />) });
  if (rows.some((r) => r.ci_id)) columns.push({ label: 'CI', cell: (r) => (r.ci_id ? <CIName id={r.ci_id} names={names} /> : <Dash />) });
  if (rows.some((r) => r.description)) columns.push({ label: 'Description', cell: (r) => r.description || <Dash /> });

  return (
    <div className="r-page r-ipam">
      <Head
        title="Address records"
        sub={<>Reservations, DHCP, devices that are not CIs and DNS names. Addresses CIs report are under <a href="#/ipam/resolve">Resolve</a>.</>}
        primary={<a className="btn btn-primary" href="#/ipam/addresses/new">New record</a>}
      />
      {rows.length === 0 ? (
        <p className="r-empty">No address records yet. Create one, or allocate the next free address of a <a href="#/ipam/prefixes">prefix</a>.</p>
      ) : (
        <>
          <FilterBar value={f.value} onChange={f.setValue} label="records" count={countText(f.shown.length, rows.length, 'record', 'records', f.filtering)} />
          <Explorer
            host={host}
            caption="Address records"
            rows={f.shown}
            columns={columns}
            rowKey={(r) => r.id}
            href={(r) => resolveHref(r.address)}
            preview={(r) => <RecordPreview key={r.id} host={host} r={r} names={names} />}
            selected={host.query.get('sel') || ''}
          />
        </>
      )}
    </div>
  );
}

function RecordPreview({ host, r, names }: { host: Host; r: AddressRecord; names: Map<string, CI> | null }) {
  const [res, setRes] = useState<Resolved | null>(null);
  const [error, setError] = useState('');
  useEffect(() => {
    let live = true;
    const t = setTimeout(() => {
      host.api<Resolved>(resolvePath(r.address)).then((x) => { if (live) setRes(x); }, (e: Error) => { if (live) setError(e.message); });
    }, 120);
    return () => { live = false; clearTimeout(t); };
  }, [host, r.address]);
  return (
    <div className="r-pv">
      <h2 className="r-pv-name mono">{hostOf(r.address)}</h2>
      <div className="r-pv-actions">
        <a className="btn btn-primary btn-small" href={'#/ipam/addresses/' + r.id + '/edit'}>Edit</a>
        <span className="r-pv-links"><a href={resolveHref(r.address)}>Resolve</a></span>
        <span className="r-spacer" />
        <button type="button" className="btn btn-small btn-danger" onClick={() => deleteRecord(host, r)}>Delete</button>
      </div>
      <RecordKV rec={r} names={names} />
      {error ? <p className="muted">Could not resolve: {error}</p>
        : !res ? <p className="muted">Resolving…</p>
        : <ResolveView host={host} res={res} names={names} withRecord={false} />}
      <History host={host} path={'/ip-addresses/' + r.id} show={showIPAM(names)} />
    </div>
  );
}
