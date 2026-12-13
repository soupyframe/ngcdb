// SPDX-License-Identifier: AGPL-3.0-only

// The address map (#/ipam/prefixes/<id>/map?block=&sel=): which addresses
// of this prefix are taken, by what, and which are free? A grid of one
// block (256 addresses: an IPv4 /24, an IPv6 /120; the whole prefix when
// it is smaller), each cell coloured by its use, and beside it what the
// selected address is. Picking a free one offers to allocate it: POST
// /api/prefixes/{id}/allocate with that address, which the server checks
// is still free under the prefix's lock. A prefix of 2 to 256 blocks
// shows every block with how full it is above the grid.
import { useEffect, useRef, useState, type CSSProperties, type FormEvent, type KeyboardEvent, type ReactNode } from 'react';
import type { Host } from '../host';
import { replaceParams } from '../host';
import { Time } from '../format';
import { Crumbs, ErrorBox, Head, StatusBadge } from '../ui/parts';
import { problemsOfError } from '../ciform/fields';
import {
  ADDRESS_STATUSES, UI_SOURCE, UUID_RE, hostOf, lastSeen, methodsText, percentText, rangeText, resolveHref,
  type AddressRecord, type IPRange, type IPUser, type Prefix, type SeenAddress,
} from './model';
import { CISelect, RecordKV, useNames } from './parts';
import { TextField, useProblems } from './form';

export interface MapCell {
  address: string;
  use: string;
  record?: AddressRecord;
  cis?: IPUser[];
  seen?: SeenAddress[];
  range_id?: string;
  child_id?: string;
}

export interface PrefixMapData {
  prefix: Prefix;
  block: string;
  prev: string | null;
  next: string | null;
  cells: MapCell[];
  ranges: IPRange[] | null;
  children: Prefix[] | null;
  blocks?: { block: string; used_percent: number }[];
}

const COLS = 16;

// USES are the cell uses in legend order, with their labels.
export const USES: [string, string][] = [
  ['free', 'Free'],
  ['record', 'Record'],
  ['ci', 'CI, no record'],
  ['seen', 'Seen, unknown'],
  ['range', 'Range'],
  ['gateway', 'Gateway'],
  ['child', 'Child prefix'],
  ['network', 'Network'],
  ['broadcast', 'Broadcast'],
];
const USE_LABEL = new Map(USES);
const STATUS_LABEL: Record<string, string> = { dhcp: 'DHCP' };

// cellClass is the cell's colour: its use, and a record's status.
export function cellClass(c: MapCell): string {
  return 'r-map-cell r-map-' + c.use + (c.use === 'record' && c.record ? ' r-map-rec-' + c.record.status : '');
}

// cellText is the part of the address that changes inside a block: the
// last octet, or the low byte of the last IPv6 group in hex.
export function cellText(address: string): string {
  if (!address.includes(':')) return address.split('.').pop() || address;
  const last = address.split(':').pop() || '0';
  return (parseInt(last || '0', 16) & 0xff).toString(16);
}

export function PrefixMapPage({ host }: { host: Host }) {
  const id = host.id;
  const [block, setBlock] = useState(host.query.get('block') || '');
  const [sel, setSel] = useState(host.query.get('sel') || '');
  const [reload, setReload] = useState(0);
  const [flash, setFlash] = useState('');
  const [data, setData] = useState<PrefixMapData | null>(null);
  const [error, setError] = useState<unknown>(null);
  const names = useNames(host);

  useEffect(() => {
    if (!UUID_RE.test(id)) return;
    let live = true;
    const q = block ? '?' + new URLSearchParams({ block }) : '';
    host.api<PrefixMapData>('/prefixes/' + id + '/map' + q).then((m) => {
      if (!live) return;
      setData(m);
      setError(null);
      document.title = m.prefix.prefix + ' map · ngcdb';
    }, (e) => { if (live) setError(e); });
    return () => { live = false; };
  }, [host, id, block, reload]);

  if (!UUID_RE.test(id)) {
    return (
      <div className="r-page">
        <Head title="Not a prefix id" />
        <p><a href="#/ipam/prefixes">Back to the prefixes</a></p>
      </div>
    );
  }
  if (error && !data) return <ErrorBox error={error} />;
  if (!data) return <p className="loading" role="status">Loading the address map…</p>;

  const p = data.prefix;
  const go = (b: string) => { setBlock(b); setSel(''); setFlash(''); replaceParams({ block: b, sel: '' }); };
  const pick = (a: string) => { setSel(a); setFlash(''); replaceParams({ sel: a }); };
  const cell = data.cells.find((c) => c.address === sel) || null;
  const counts = new Map<string, number>();
  for (const c of data.cells) counts.set(c.use, (counts.get(c.use) || 0) + 1);
  const back = '#/ipam/prefixes?sel=' + p.id;

  return (
    <div className="r-page r-ipam r-map-page">
      <Crumbs trail={[['Prefixes', '#/ipam/prefixes'], [p.prefix, back], ['Address map', null]]} />
      <Head title={p.prefix + ' address map'} sub={<><StatusBadge status={p.status} />{p.name ? <> {p.name}</> : null}</>} />
      {data.blocks?.length ? <Blocks blocks={data.blocks} current={data.block} go={go} /> : null}
      <div className="r-map-nav">
        {data.prev ? <button type="button" className="btn btn-small" onClick={() => go(hostOf(data.prev!))}>← {data.prev}</button> : null}
        <strong className="mono">{data.block}</strong>
        {data.next ? <button type="button" className="btn btn-small" onClick={() => go(hostOf(data.next!))}>{data.next} →</button> : null}
        {data.prev || data.next ? <GoTo prefix={p.prefix} go={go} /> : null}
      </div>
      <ul className="r-map-legend" aria-label="Uses in this block">
        {USES.filter(([u]) => counts.get(u)).map(([u, label]) => (
          <li key={u}><span className={'r-map-swatch r-map-' + u} aria-hidden="true" /> {label} {counts.get(u)}</li>
        ))}
      </ul>
      <div className="r-map-body">
        <Grid cells={data.cells} sel={sel} pick={pick} />
        <aside className="r-map-side" aria-live="polite">
          {flash ? <p className="r-notice" role="status">{flash}</p> : null}
          {cell ? (
            <CellPanel key={cell.address + ':' + reload} host={host} p={p} cell={cell} data={data} names={names}
              allocated={() => { setReload((n) => n + 1); setFlash('Allocated ' + cell.address + '.'); }} />
          ) : (
            <p className="muted">
              {counts.get('free') && !p.managed_by ? 'Pick an address to see what uses it. Pick a free one to allocate it.' : counts.get('free') ? 'Pick an address to see what uses it.' : 'No free address in this block. Pick one to see what uses it.'}
            </p>
          )}
        </aside>
      </div>
    </div>
  );
}

// Grid draws the cells as buttons in rows of 16; arrow keys move between
// them, Home and End to the ends of a row.
function Grid({ cells, sel, pick }: { cells: MapCell[]; sel: string; pick(a: string): void }) {
  const ref = useRef<HTMLDivElement>(null);
  const selIdx = cells.findIndex((c) => c.address === sel);
  const [focus, setFocus] = useState(selIdx >= 0 ? selIdx : 0);
  useEffect(() => { if (selIdx >= 0) setFocus(selIdx); }, [selIdx]);

  const onKey = (e: KeyboardEvent) => {
    const step: Record<string, number> = { ArrowLeft: -1, ArrowRight: 1, ArrowUp: -COLS, ArrowDown: COLS };
    let to = focus;
    if (e.key in step) to = focus + step[e.key];
    else if (e.key === 'Home') to = focus - (focus % COLS);
    else if (e.key === 'End') to = Math.min(cells.length - 1, focus - (focus % COLS) + COLS - 1);
    else return;
    e.preventDefault();
    e.stopPropagation();
    if (to < 0 || to >= cells.length) return;
    setFocus(to);
    (ref.current?.querySelectorAll('button')[to] as HTMLButtonElement | undefined)?.focus();
  };

  return (
    <div className="r-map-grid" ref={ref} role="group" aria-label="Addresses" onKeyDown={onKey}>
      {cells.map((c, i) => (
        <button key={c.address} type="button" className={cellClass(c) + (c.address === sel ? ' r-map-sel' : '')}
          tabIndex={i === focus ? 0 : -1} aria-pressed={c.address === sel}
          aria-label={c.address + ': ' + useText(c)} title={c.address + ': ' + useText(c)}
          onClick={() => { setFocus(i); pick(c.address); }}>
          {cellText(c.address)}
        </button>
      ))}
    </div>
  );
}

function useText(c: MapCell): string {
  if (c.use === 'record' && c.record) return 'record, ' + (STATUS_LABEL[c.record.status] || c.record.status) + (c.record.dns_name ? ', ' + c.record.dns_name : '');
  if (c.use === 'ci' && c.cis?.length) return c.cis.map((u) => u.name).join(', ');
  return (USE_LABEL.get(c.use) || c.use).toLowerCase();
}

// Blocks is the overview of a prefix of several blocks: one tile per block,
// shaded by how full it is.
function Blocks({ blocks, current, go }: { blocks: { block: string; used_percent: number }[]; current: string; go(b: string): void }) {
  return (
    <div className="r-map-blocks" role="group" aria-label="Blocks of the prefix">
      {blocks.map((b) => (
        <button key={b.block} type="button" className={'r-map-block' + (b.block === current ? ' r-map-sel' : '')}
          style={{ '--fill': String(Math.round(b.used_percent)) } as CSSProperties}
          aria-pressed={b.block === current} title={b.block + ': ' + percentText(b.used_percent) + ' taken'}
          aria-label={b.block + ': ' + percentText(b.used_percent) + ' taken'} onClick={() => go(hostOf(b.block))} />
      ))}
    </div>
  );
}

// GoTo shows the block holding an address, in a prefix too large to page.
function GoTo({ prefix, go }: { prefix: string; go(a: string): void }) {
  const [v, setV] = useState('');
  return (
    <form className="r-map-goto" onSubmit={(e) => { e.preventDefault(); if (v.trim()) go(v.trim()); }}>
      <label htmlFor="map-goto" className="visually-hidden">Show the block holding</label>
      <input id="map-goto" className="mono" placeholder={'an address in ' + prefix} value={v} onChange={(e) => setV(e.target.value)} />
      <button type="submit" className="btn btn-small">Show</button>
    </form>
  );
}

function CellPanel({ host, p, cell, data, names, allocated }: {
  host: Host;
  p: Prefix;
  cell: MapCell;
  data: PrefixMapData;
  names: ReturnType<typeof useNames>;
  allocated(): void;
}) {
  const a = cell.address;
  const range = data.ranges?.find((r) => r.id === cell.range_id);
  const child = data.children?.find((c) => c.id === cell.child_id);
  const parts: ReactNode[] = [];
  if (child) {
    parts.push(
      <p key="child">
        In the child prefix <a className="mono" href={'#/ipam/prefixes?sel=' + child.id}>{child.prefix}</a>
        {child.name ? <> {child.name}</> : null}, which hands out its own addresses.{' '}
        <a href={'#/ipam/prefixes/' + child.id + '/map?' + new URLSearchParams({ block: a, sel: a })}>Its map</a>
      </p>,
    );
  }
  if (cell.use === 'network') parts.push(<p key="net">{a.includes(':') ? 'The subnet-router address' : 'The network address'}: never handed out.</p>);
  if (cell.use === 'broadcast') parts.push(<p key="bc">The broadcast address: never handed out.</p>);
  if (cell.use === 'gateway') parts.push(<p key="gw">A prefix's gateway: never handed out.</p>);
  if (range) {
    parts.push(
      <p key="range">
        In the {range.status === 'dhcp' ? 'DHCP pool' : range.status + ' range'}{' '}
        <a className="mono" href={'#/ipam/ranges?sel=' + range.id}>{rangeText(range)}</a>{range.name ? <> {range.name}</> : null}.
      </p>,
    );
  }
  if (cell.record) {
    parts.push(
      <div key="rec">
        {cell.use !== 'record' ? <h3 className="r-pv-h">Record</h3> : null}
        <RecordKV rec={cell.record} names={names} />
        <div className="r-actions">
          <a className="btn btn-small" href={'#/ipam/addresses/' + cell.record.id + '/edit'}>Edit record</a>
        </div>
      </div>,
    );
  }
  if (cell.cis?.length) {
    parts.push(
      <div key="cis">
        <h3 className="r-pv-h">Used by</h3>
        <ul className="pv-list">
          {cell.cis.map((u) => <li key={u.id}><a href={'#/cis/' + u.id}>{u.name}</a> <span className="muted">{u.type}</span></li>)}
        </ul>
      </div>,
    );
  }
  if (cell.seen?.length) {
    parts.push(
      <p key="seen">
        Responding ({methodsText(cell.seen)}), last seen <Time iso={lastSeen(cell.seen)} rel />.
        {!cell.record && !cell.cis?.length ? ' No record and no CI.' : null}
      </p>,
    );
  }
  const recordable = !cell.record && cell.use !== 'free' && cell.use !== 'child' && cell.use !== 'network' && cell.use !== 'broadcast';
  return (
    <div className="r-pv">
      <h2 className="r-pv-name mono">{a}</h2>
      <div className="r-pv-sub">{USE_LABEL.get(cell.use) || cell.use}</div>
      {cell.use === 'free' ? (
        p.managed_by
          ? <p className="muted">Free in {p.managed_by === 'azure' ? 'Azure' : p.managed_by}, which hands out this prefix's addresses itself.</p>
          : <Allocate host={host} p={p} address={a} allocated={allocated} />
      ) : parts}
      <div className="r-actions">
        {recordable ? (
          <a className="btn btn-small" href={'#/ipam/addresses/new?' + new URLSearchParams({ address: a, ...(cell.cis?.length === 1 ? { ci: cell.cis[0].id } : {}) })}>Record it</a>
        ) : null}
        <a href={resolveHref(a)}>Resolve</a>
      </div>
    </div>
  );
}

const KEYS = new Set(['address', 'status', 'ci_id', 'dns_name', 'description']);

// Allocate is the record form for one free address.
function Allocate({ host, p, address, allocated }: { host: Host; p: Prefix; address: string; allocated(): void }) {
  const [status, setStatus] = useState('active');
  const [ciID, setCI] = useState('');
  const [dns, setDNS] = useState('');
  const [desc, setDesc] = useState('');
  const [busy, setBusy] = useState(false);
  const pr = useProblems(KEYS);

  if (p.status !== 'active') {
    return <p className="muted">Free, but {p.prefix} is {p.status}: only active prefixes hand out addresses.</p>;
  }
  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    pr.clear();
    setBusy(true);
    try {
      await host.api<AddressRecord>('/prefixes/' + p.id + '/allocate', {
        method: 'POST',
        body: { address, status, ci_id: ciID, dns_name: dns.trim(), description: desc.trim(), source: UI_SOURCE },
      });
      allocated();
    } catch (e) {
      setBusy(false);
      pr.show('Not allocated:', problemsOfError(e));
    }
  };
  const set = (k: string, f: (v: string) => void) => (v: string) => { f(v); pr.clearKey(k); };
  return (
    <form className="r-form r-map-alloc" noValidate onSubmit={submit} aria-label={'Allocate ' + address}>
      {pr.summaryBox}
      <div className="field form-field">
        <label htmlFor="map-status">Status</label>
        <select id="map-status" value={status} onChange={(e) => set('status', setStatus)(e.target.value)}>
          {ADDRESS_STATUSES.map((s) => <option key={s} value={s}>{STATUS_LABEL[s] || s}</option>)}
        </select>
        {pr.err('status') ? <div className="field-error">{pr.err('status')}</div> : null}
      </div>
      <TextField id="map-dns" label="DNS name" value={dns} onChange={set('dns_name', setDNS)} error={pr.err('dns_name')} placeholder="app01.example.local" mono />
      <TextField id="map-desc" label="Description" value={desc} onChange={set('description', setDesc)} error={pr.err('description')} />
      <CISelect host={host} id="map-ci" value={ciID} onChange={set('ci_id', setCI)} error={pr.err('ci_id')} />
      <div className="form-actions">
        <button type="submit" className="btn btn-primary" disabled={busy}>{busy ? 'Allocating…' : 'Allocate ' + address}</button>
      </div>
    </form>
  );
}
