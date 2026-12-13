// SPDX-License-Identifier: AGPL-3.0-only

// Ranges (#/ipam/ranges?q=&sel=): which blocks of addresses are set aside,
// as DHCP pools or reserved, and in which prefixes? A range needs no
// prefix around it, so this list is where one outside every prefix shows.
// With Edit and Delete; ranges are made here (RangeForm.tsx).
import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { Explorer, type Column } from '../Explorer';
import { Dash, Time } from '../format';
import type { Host } from '../host';
import { ErrorBox, Head, StatusBadge } from '../ui/parts';
import { rangeText, type IPRange, type Prefix } from './model';
import { FilterBar, History, PrefixList, countText, deleteRange, showIPAM, useFilter } from './parts';
import { IPAM_SUB } from './Prefixes';

// addrBig turns an IP address into a number (IPv6 with "::" too).
export function addrBig(addr: string): bigint {
  if (!addr.includes(':')) return addr.split('.').reduce((n, o) => (n << 8n) + BigInt(Number(o)), 0n);
  const [head, tail] = addr.split('::');
  const h = head ? head.split(':') : [];
  const t = tail ? tail.split(':') : [];
  const groups = addr.includes('::') ? [...h, ...Array(8 - h.length - t.length).fill('0'), ...t] : h;
  return groups.reduce((n, g) => (n << 16n) + BigInt(parseInt(g || '0', 16)), 0n);
}

// overlaps reports whether r has an address in prefix p.
export function overlaps(r: IPRange, p: Prefix): boolean {
  const [net, len] = p.prefix.split('/');
  const v6 = net.includes(':');
  if (v6 !== r.start_address.includes(':')) return false;
  const lo = addrBig(net);
  const hi = lo + (1n << BigInt((v6 ? 128 : 32) - Number(len))) - 1n;
  return addrBig(r.start_address) <= hi && addrBig(r.end_address) >= lo;
}

function sizeText(size: string): string {
  return size.length > 15 ? Number(size).toExponential(1) : Number(size).toLocaleString();
}

export function Ranges({ host }: { host: Host }) {
  const [data, setData] = useState<{ ranges: IPRange[]; prefixes: Prefix[] } | null>(null);
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    document.title = 'Ranges · ngcdb';
    Promise.all([host.api<IPRange[]>('/ip-ranges'), host.api<Prefix[]>('/prefixes')])
      .then(([ranges, prefixes]) => setData({ ranges: ranges || [], prefixes: prefixes || [] }), setError);
  }, [host]);
  useEffect(() => {
    if (data) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
  }, [data]);

  const rows = data?.ranges || [];
  const text = useMemo(() => (r: IPRange) => [r.start_address, r.end_address, r.status, r.name, r.description].join('\n'), []);
  const f = useFilter(host, rows, text);

  if (error) return <ErrorBox error={error} />;
  if (!data) return <p className="loading" role="status">Loading ranges…</p>;

  const columns: Column<IPRange>[] = [
    { label: 'Range', cell: (r) => <span className="mono">{rangeText(r)}</span> },
    { label: 'Status', className: 'r-col-status', cell: (r) => <StatusBadge status={r.status} /> },
    { label: 'Size', num: true, cell: (r) => sizeText(r.size) },
  ];
  if (rows.some((r) => r.name)) columns.push({ label: 'Name', cell: (r) => r.name || <Dash /> });
  if (rows.some((r) => r.description)) columns.push({ label: 'Description', cell: (r) => r.description || <Dash /> });

  return (
    <div className="r-page r-ipam">
      <Head title="Ranges" sub={IPAM_SUB} primary={<a className="btn btn-primary" href="#/ipam/ranges/new">New range</a>} />
      {rows.length === 0 ? (
        <p className="r-empty">No ranges yet. A range sets aside a DHCP pool or a reserved block: <a href="#/ipam/ranges/new">create one</a>.</p>
      ) : (
        <>
          <FilterBar value={f.value} onChange={f.setValue} label="ranges" count={countText(f.shown.length, rows.length, 'range', 'ranges', f.filtering)} />
          <Explorer
            host={host}
            caption="Ranges"
            rows={f.shown}
            columns={columns}
            rowKey={(r) => r.id}
            preview={(r) => {
              // Most specific first.
              const inside = data.prefixes.filter((p) => overlaps(r, p))
                .sort((a, b) => Number(b.prefix.split('/')[1]) - Number(a.prefix.split('/')[1]));
              const facts: [string, ReactNode][] = [
                ['Size', sizeText(r.size) + (r.size === '1' ? ' address' : ' addresses')],
                ['Name', r.name || null],
                ['Description', r.description || null],
                ['Updated', <Time iso={r.updated_at} rel />],
              ];
              return (
                <div className="r-pv" key={r.id}>
                  <h2 className="r-pv-name mono">{rangeText(r)}</h2>
                  <div className="r-pv-sub"><StatusBadge status={r.status} /></div>
                  <div className="r-pv-actions">
                    <a className="btn btn-primary btn-small" href={'#/ipam/ranges/' + r.id + '/edit'}>Edit</a>
                    <span className="r-spacer" />
                    <button type="button" className="btn btn-small btn-danger" onClick={() => deleteRange(host, r)}>Delete</button>
                  </div>
                  <dl className="kv">
                    {facts.filter(([, x]) => x !== null).map(([k, x]) => [<dt key={k + ':k'}>{k}</dt>, <dd key={k + ':v'}>{x}</dd>])}
                  </dl>
                  <h3 className="r-pv-h">In prefixes</h3>
                  <PrefixList prefixes={inside} empty="No prefix holds this range." />
                  <History host={host} path={'/ip-ranges/' + r.id} show={showIPAM(null)} />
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
