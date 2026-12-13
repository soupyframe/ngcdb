// SPDX-License-Identifier: AGPL-3.0-only

// VLANs (#/ipam/vlans?q=&sel=): which VLANs are there, and which prefixes
// are on the selected one? With Edit, Delete and "New prefix on this VLAN".
// VLANs are made here (VLANForm.tsx): ngcdb is their source of truth.
import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { Explorer, type Column } from '../Explorer';
import { Dash, Time } from '../format';
import type { Host } from '../host';
import { Count, ErrorBox, Head } from '../ui/parts';
import type { Prefix, VLAN } from './model';
import { FilterBar, History, PrefixList, countText, deleteVLAN, showIPAM, useFilter } from './parts';
import { IPAM_SUB } from './Prefixes';

export function VLANs({ host }: { host: Host }) {
  const [data, setData] = useState<{ prefixes: Prefix[]; vlans: VLAN[] } | null>(null);
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    document.title = 'VLANs · ngcdb';
    Promise.all([host.api<VLAN[]>('/vlans'), host.api<Prefix[]>('/prefixes')])
      .then(([vlans, prefixes]) => setData({ vlans: vlans || [], prefixes: prefixes || [] }), setError);
  }, [host]);
  useEffect(() => {
    if (data) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
  }, [data]);

  const byVLAN = useMemo(() => {
    const m = new Map<string, Prefix[]>();
    for (const p of data?.prefixes || []) if (p.vlan_id) m.set(p.vlan_id, [...(m.get(p.vlan_id) || []), p]);
    return m;
  }, [data]);
  const rows = data?.vlans || [];
  const text = useMemo(() => (v: VLAN) => [v.vid, v.name, v.site, v.description].join('\n'), []);
  const f = useFilter(host, rows, text);

  if (error) return <ErrorBox error={error} />;
  if (!data) return <p className="loading" role="status">Loading VLANs…</p>;

  const columns: Column<VLAN>[] = [
    { label: 'VID', num: true, cell: (v) => String(v.vid) },
    { label: 'Name', cell: (v) => v.name },
  ];
  if (rows.some((v) => v.site)) columns.push({ label: 'Site', cell: (v) => v.site || <Dash /> });
  columns.push({ label: 'Prefixes', num: true, cell: (v) => (byVLAN.get(v.id)?.length ? String(byVLAN.get(v.id)!.length) : <Dash />) });
  if (rows.some((v) => v.description)) columns.push({ label: 'Description', cell: (v) => v.description || <Dash /> });

  return (
    <div className="r-page r-ipam">
      <Head title="VLANs" sub={IPAM_SUB} primary={<a className="btn btn-primary" href="#/ipam/vlans/new">New VLAN</a>} />
      {rows.length === 0 ? (
        <p className="r-empty">No VLANs yet. <a href="#/ipam/vlans/new">Create one</a>, or import YAML with <code>ngcdbctl ipam apply</code>.</p>
      ) : (
        <>
          <FilterBar value={f.value} onChange={f.setValue} label="VLANs" count={countText(f.shown.length, rows.length, 'VLAN', 'VLANs', f.filtering)} />
          <Explorer
            host={host}
            caption="VLANs"
            rows={f.shown}
            columns={columns}
            rowKey={(v) => v.id}
            preview={(v) => {
              const mine = byVLAN.get(v.id) || [];
              const facts: [string, ReactNode][] = [
                ['Site', v.site || null],
                ['Description', v.description || null],
                ['Updated', <Time iso={v.updated_at} rel />],
              ];
              return (
                <div className="r-pv" key={v.id}>
                  <h2 className="r-pv-name">VLAN {v.vid} {v.name}</h2>
                  <div className="r-pv-actions">
                    <a className="btn btn-primary btn-small" href={'#/ipam/vlans/' + v.id + '/edit'}>Edit</a>
                    <span className="r-pv-links">
                      <a href={'#/ipam/prefixes/new?' + new URLSearchParams({ vlan: v.id, site: v.site })}>New prefix on this VLAN</a>
                    </span>
                    <span className="r-spacer" />
                    <button type="button" className="btn btn-small btn-danger" onClick={() => deleteVLAN(host, v, mine.length)}>Delete</button>
                  </div>
                  <dl className="kv">
                    {facts.filter(([, x]) => x !== null).map(([k, x]) => [<dt key={k + ':k'}>{k}</dt>, <dd key={k + ':v'}>{x}</dd>])}
                  </dl>
                  <h3 className="r-pv-h">Prefixes{mine.length ? <Count n={mine.length} /> : null}</h3>
                  <PrefixList prefixes={mine} empty="No prefix is on this VLAN." />
                  <History host={host} path={'/vlans/' + v.id} show={showIPAM(null)} />
                </div>
              );
            }}
            selected={host.query.get('sel') || ''}
          />
        </>
      )}
    </div>
  );
}
