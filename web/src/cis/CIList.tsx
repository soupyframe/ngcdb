// SPDX-License-Identifier: AGPL-3.0-only

// The CI list (#/cis?type=&status=&drift=1&q=&cols=&sort=&sel=): which
// CIs are there, and which of them need attention? A list of the CIs that
// match the filters, with a preview of the selected one. Columns, sort and
// CSV export are in table.tsx.
import { useEffect, useMemo, useState } from 'react';
import { Explorer } from '../Explorer';
import { plural, scalarText } from '../format';
import { replaceParams, type Host } from '../host';
import { keyLabel, propsOf, schemaOf, typeLabel, type CIType } from '../schema';
import { ErrorBox, Head } from '../ui/parts';
import type { CI } from '../ci/model';
import { CIPreview } from './Preview';
import { BulkEdit } from './BulkEdit';
import {
  FIELDS, attributeKeys, columns as tableColumns, defaultColumns, nextSort, saveView, savedView, sortRows, toCSV, type View,
} from './table';

export const CI_LIMIT = 5000; // the API's largest page, as the shell's snapshot
const STATUSES = ['active', 'stale', 'retired', 'planned'];

// haystack is the text a CI is found by: name, owner, type, tags, id and
// every attribute key and value.
function haystack(c: CI): string {
  const parts: string[] = [c.name, c.owner || '', c.id, c.type, ...(c.tags || [])];
  for (const [k, st] of Object.entries(c.attributes || {})) {
    parts.push(k);
    for (const v of [st.intended, st.observed, ...(st.other_sources || [])]) if (v) parts.push(scalarText(v.value));
  }
  return parts.join('\n').toLowerCase();
}

// listHash is the list's URL for a set of filters; changing one is a new
// history entry, and the shell re-routes (its sidebar marks the view).
function listHash(f: { type: string; status: string; drift: boolean; q: string }): string {
  const p = new URLSearchParams();
  if (f.type) p.set('type', f.type);
  if (f.status) p.set('status', f.status);
  if (f.drift) p.set('drift', '1');
  if (f.q) p.set('q', f.q);
  const s = p.toString();
  return '#/cis' + (s ? '?' + s : '');
}

interface Loaded {
  cis: CI[];
  truncated: boolean;
  types: CIType[];
}

export function CIList({ host }: { host: Host }) {
  const q = host.query;
  const typeName = q.get('type') || '';
  const status = STATUSES.includes(q.get('status') || '') ? q.get('status')! : '';
  const driftOnly = q.get('drift') === '1';
  const [data, setData] = useState<Loaded | null>(null);
  const [reload, setReload] = useState(0);
  // picked: the CIs ticked for a bulk edit (by id); editing: its panel is open.
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [editing, setEditing] = useState(false);
  const [flash, setFlash] = useState('');
  const [error, setError] = useState<unknown>(null);
  const [text, setText] = useState(() => q.get('q') || '');
  const [needle, setNeedle] = useState(text.trim().toLowerCase());
  // view: the columns (null: the default) and sort, from the URL, else as
  // this browser last left the list of this type.
  const [view, setView] = useState<View>(() => {
    if (q.has('cols') || q.has('sort')) {
      const cols = q.get('cols');
      return { cols: cols ? cols.split(',').filter(Boolean) : null, sort: q.get('sort') || '' };
    }
    const saved = savedView(typeName);
    return saved || { cols: null, sort: '' };
  });
  // A view restored from the browser goes into the URL too, so a copied
  // link shows what this list shows.
  useEffect(() => {
    if (!q.has('cols') && !q.has('sort') && (view.cols || view.sort)) {
      replaceParams({ cols: view.cols ? view.cols.join(',') : '', sort: view.sort });
    }
    // Once, when the list opens.
  }, []);

  useEffect(() => {
    let live = true;
    (async () => {
      const [types, all] = await Promise.all([host.api<CIType[]>('/types'), host.cis<CI>()]);
      let cis: CI[];
      if (all.truncated && (typeName || status)) {
        // More CIs than one page holds: let the server narrow this list.
        const params = new URLSearchParams({ limit: String(CI_LIMIT) });
        if (typeName) params.set('type', typeName);
        if (status) params.set('status', status);
        cis = await host.api<CI[]>('/cis?' + params);
      } else {
        cis = all.cis.filter((c) => (!typeName || c.type === typeName) && (!status || c.status === status));
      }
      return { cis, truncated: cis.length >= CI_LIMIT, types };
    })().then((d) => { if (live) setData(d); }, (e) => { if (live) setError(e); });
    return () => { live = false; };
  }, [host, typeName, status, reload]);

  useEffect(() => {
    if (data) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
  }, [data]);

  // The filter waits for a pause in typing before narrowing the list.
  useEffect(() => {
    const t = setTimeout(() => {
      setNeedle(text.trim().toLowerCase());
      replaceParams({ q: text.trim() });
    }, 120);
    return () => clearTimeout(t);
  }, [text]);

  const typeByName = useMemo(() => new Map((data?.types || []).map((t) => [t.name, t])), [data]);
  const type = typeByName.get(typeName);
  const title = driftOnly ? 'Drifting ' + (type ? typeLabel(type) : 'CIs') : type ? typeLabel(type) : 'Configuration items';
  useEffect(() => { document.title = title + ' · ngcdb'; }, [title]);

  const rows = useMemo(() => {
    let list = data?.cis || [];
    if (driftOnly) list = list.filter((c) => (c.drift || []).length && c.status !== 'retired');
    return sortRows(list, view.sort, typeByName);
  }, [data, driftOnly, view.sort, typeByName]);
  const hay = useMemo(() => new Map(rows.map((c) => [c, haystack(c)])), [rows]);
  const shown = useMemo(() => (needle ? rows.filter((c) => hay.get(c)!.includes(needle)) : rows), [rows, hay, needle]);

  // The columns on offer: the CI's fields and the listed types'
  // attributes; an id in the URL that is neither is dropped.
  const attrKeys = useMemo(() => attributeKeys(rows, type, typeByName), [rows, type, typeByName]);
  // used: the attribute keys some listed CI has a value for.
  const used = useMemo(() => {
    const u = new Set<string>();
    for (const c of rows) for (const [k, st] of Object.entries(c.attributes || {})) if (st.intended || st.observed) u.add(k);
    return u;
  }, [rows]);
  const offered = useMemo(() => new Set([...FIELDS.map(([id]) => id), ...attrKeys]), [attrKeys]);
  const ids = useMemo(
    () => (view.cols ? view.cols.filter((id) => offered.has(id)) : defaultColumns(rows, type)),
    [view.cols, offered, rows, type],
  );
  const columns = useMemo(() => tableColumns(ids, typeByName, type), [ids, typeByName, type]);

  // The ticked CIs the list shows: one the filter hides is left out of
  // the edit (and the count), so nothing changes that isn't in view.
  const pickedCIs = useMemo(() => shown.filter((c) => picked.has(c.id)), [shown, picked]);

  const changeView = (v: View) => {
    setView(v);
    replaceParams({ cols: v.cols ? v.cols.join(',') : '', sort: v.sort });
    saveView(typeName, v.cols || v.sort ? v : null);
  };
  const toggle = (id: string, on: boolean) => {
    const next = on ? [...ids.filter((x) => x !== id), id] : ids.filter((x) => x !== id);
    changeView({ cols: next, sort: !on && (view.sort === id || view.sort === '-' + id) ? '' : view.sort });
  };
  const exportCSV = () => {
    const blob = new Blob([toCSV(shown, ids, typeByName, type)], { type: 'text/csv;charset=utf-8' });
    const a = document.createElement('a');
    a.href = URL.createObjectURL(blob);
    a.download = (typeName || 'cis') + (status ? '-' + status : '') + '.csv';
    document.body.append(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(a.href), 1000);
  };

  const go = (over: Partial<{ status: string; drift: boolean }>) => {
    location.hash = listHash({ type: typeName, status, drift: driftOnly, q: text.trim(), ...over });
  };

  if (error) return <ErrorBox error={error} />;
  if (!data) return <p className="loading" role="status">Loading CIs…</p>;

  const note = data.truncated ? ` (the first ${CI_LIMIT}; narrow by type or status to see the rest)` : '';
  const count = needle
    ? `${shown.length} of ${rows.length} CIs match${note}`
    : `${rows.length} ${plural(rows.length, 'CI', 'CIs')}${note}`;

  return (
    <div className="r-page r-cis">
      <Head
        title={title}
        sub={type
          ? <><a href={'#/types/' + encodeURIComponent(type.name)}>Type {type.name}</a>{type.description ? ' · ' + type.description : ''}</>
          : 'All CI types'}
        extra={!type || schemaOf(type)['x-ngcdb-inventory'] === true ? <a className="btn" href="#/hosts/new">Add a host</a> : undefined}
        primary={<a className="btn btn-primary" href={'#/cis/new' + (type ? '?type=' + encodeURIComponent(type.name) : '')}>{type ? 'New ' + type.name : 'New CI'}</a>}
      />
      {typeName && !type ? <div className="error-box" role="alert">There is no type named "{typeName}".</div> : null}
      <div className="filters" role="search">
        <div className="field">
          <label htmlFor="f-status">Status</label>
          <select id="f-status" value={status} onChange={(e) => go({ status: e.target.value })}>
            <option value="">any</option>
            {STATUSES.map((s) => <option key={s} value={s}>{s}</option>)}
          </select>
        </div>
        <div className="field">
          <span className="label">Drift</span>
          <label className="check" htmlFor="f-drift">
            <input type="checkbox" id="f-drift" checked={driftOnly} onChange={(e) => go({ drift: e.target.checked })} /> drifting only
          </label>
        </div>
        <div className="field grow">
          <label htmlFor="f-q">Filter</label>
          <input id="f-q" type="search" placeholder="Filter this list" autoComplete="off" value={text}
            aria-describedby="list-count" onChange={(e) => setText(e.target.value)} />
        </div>
      </div>
      {flash ? <p className="r-notice" role="status">{flash}</p> : null}
      {editing && pickedCIs.length ? (
        <BulkEdit host={host} cis={pickedCIs} typeByName={typeByName} cancel={() => setEditing(false)}
          done={(n) => { setEditing(false); setPicked(new Set()); setFlash('Updated ' + n + (n === 1 ? ' CI.' : ' CIs.')); host.changed(); setReload((r) => r + 1); }} />
      ) : null}
      <div className="r-list-tools">
        <p className="muted" role="status" id="list-count">{count}</p>
        {pickedCIs.length ? (
          <span className="r-picked">
            {pickedCIs.length} selected{' '}
            <button type="button" className="btn btn-small btn-primary" onClick={() => { setFlash(''); setEditing(true); }} disabled={editing}>Edit {pickedCIs.length === 1 ? 'it' : 'them'}</button>{' '}
            <button type="button" className="link-btn" onClick={() => { setPicked(new Set()); setEditing(false); }}>Clear</button>
          </span>
        ) : null}
        <ColumnChooser fields={FIELDS} attrs={attrKeys.map((k) => [k, cap(keyLabel(k, type ? propsOf(type)[k] : findProp(typeByName, k))), used.has(k)])}
          chosen={ids} toggle={toggle} custom={view.cols !== null}
          reset={() => changeView({ cols: null, sort: view.sort })} />
        <button type="button" className="btn btn-small" onClick={exportCSV} disabled={!shown.length}
          title="The CIs this list shows, with its columns">Export CSV</button>
      </div>
      <Explorer
        host={host}
        caption={title}
        rows={shown}
        columns={columns}
        rowKey={(c) => c.id}
        href={(c) => '#/cis/' + c.id}
        preview={(c) => (
          <CIPreview key={c.id} ci={c} type={typeByName.get(c.type)} />
        )}
        selected={q.get('sel') || ''}
        selection={picked}
        onSelect={(keys, on) => setPicked((p) => { const n = new Set(p); for (const k of keys) { if (on) n.add(k); else n.delete(k); } return n; })}
        rowLabel={(c) => c.name}
        sort={view.sort}
        onSort={(id) => changeView({ cols: view.cols, sort: nextSort(view.sort, id) })}
      />
    </div>
  );
}

function findProp(typeByName: Map<string, CIType>, k: string) {
  for (const t of typeByName.values()) {
    const p = propsOf(t)[k];
    if (p) return p;
  }
  return undefined;
}

// ColumnChooser adds and removes the list's columns: the CI's fields and
// the attributes of the listed types, those some listed CI has a value for
// first, the rest folded. A new column goes last.
function ColumnChooser({ fields, attrs, chosen, toggle, custom, reset }: {
  fields: [string, string][];
  attrs: [string, string, boolean][];
  chosen: string[];
  toggle(id: string, on: boolean): void;
  custom: boolean;
  reset(): void;
}) {
  const box = (id: string, label: string) => (
    <label key={id} className="check">
      <input type="checkbox" checked={chosen.includes(id)} onChange={(e) => toggle(id, e.target.checked)} /> {label}
    </label>
  );
  const byLabel = (a: [string, string, boolean], b: [string, string, boolean]) => a[1].localeCompare(b[1]);
  const inUse = attrs.filter((a) => a[2] || chosen.includes(a[0])).sort(byLabel);
  const unused = attrs.filter((a) => !a[2] && !chosen.includes(a[0])).sort(byLabel);
  return (
    <details className="r-cols">
      <summary className="btn btn-small">Columns</summary>
      <div className="r-cols-pop">
        <fieldset>
          <legend>CI</legend>
          {fields.map(([id, label]) => box(id, label))}
        </fieldset>
        {inUse.length ? (
          <fieldset>
            <legend>Attributes</legend>
            {inUse.map(([id, label]) => box(id, label))}
          </fieldset>
        ) : null}
        {unused.length ? (
          <details className="r-cols-more">
            <summary>{unused.length} with no value in this list</summary>
            <fieldset>
              <legend className="visually-hidden">Attributes with no value</legend>
              {unused.map(([id, label]) => box(id, label))}
            </fieldset>
          </details>
        ) : null}
        {custom ? <button type="button" className="link-btn" onClick={reset}>Back to the default columns</button> : null}
      </div>
    </details>
  );
}

function cap(s: string): string {
  return s.replace(/^./, (c) => c.toUpperCase());
}
