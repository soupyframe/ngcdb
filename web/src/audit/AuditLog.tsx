// SPDX-License-Identifier: AGPL-3.0-only

// The audit log (#/audit?entity=&entity_id=&op=&actor=&source=&since=&until=&sel=):
// who changed what, and when? Every change_log row, newest first, a page at
// a time; the preview has the diff. The server leaves out what only an
// administrator may see (tokens, people, sessions).
import { useEffect, useRef, useState, type ReactNode } from 'react';
import { Explorer, type Column } from '../Explorer';
import { Segmented, Time, actorText, plural } from '../format';
import { pushParams, replaceParams, type Host } from '../host';
import type { Change } from '../ci/model';
import { Value } from '../ui/Value';
import { ErrorBox, Head } from '../ui/parts';
import {
  ENTITIES, HOURS, OPS, WINDOWS, apiQuery, entityLabel, fieldLabel, fieldsText, filtersFrom, isoTime, key, localTime,
  objectHref, objectName, opText, urlParams, whenOf, type AuditObject, type AuditPage, type Filters, type Objects,
} from './model';

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const FOLD = 400; // characters of a nested value shown before "Show"
const SOURCES = ['ui', 'api', 'schema-dir', 'oidc', 'cli'];

interface Loaded {
  changes: Change[];
  objects: Objects;
  next: number | null;
  searchedTo: string;
  hidden: string[];
}

// add appends a page to what is loaded.
function add(was: Loaded | null, page: AuditPage): Loaded {
  const objects: Objects = new Map(was?.objects);
  for (const o of page.objects) objects.set(key(o.entity, o.id), o);
  return {
    changes: [...(was?.changes || []), ...page.changes],
    objects,
    next: page.next,
    searchedTo: page.searched_to || '',
    hidden: page.hidden,
  };
}

export function AuditLog({ host }: { host: Host }) {
  const [filters, setFilters] = useState<Filters>(() => filtersFrom(host.query));
  const [between, setBetween] = useState(() => whenOf(filters) === 'between');
  const [admin, setAdmin] = useState(false);
  const [data, setData] = useState<Loaded | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [older, setOlder] = useState<{ busy: boolean; error: unknown }>({ busy: false, error: null });
  const focused = useRef(false);
  const view = JSON.stringify(filters);
  const current = useRef(view);
  current.current = view;

  useEffect(() => {
    document.title = 'Audit log · ngcdb';
    host.api<{ scopes?: string[] }>('/me').then((me) => setAdmin(!!me.scopes?.includes('admin')), () => { /* the list reports it */ });
  }, [host]);

  useEffect(() => {
    let live = true;
    setData(null);
    setError(null);
    setOlder({ busy: false, error: null });
    host.api<AuditPage>(apiQuery(filters, null)).then(
      (page) => { if (live) setData(add(null, page)); },
      (e) => { if (live) setError(e); },
    );
    return () => { live = false; };
  }, [host, view]);

  useEffect(() => {
    if (data && !focused.current) {
      focused.current = true;
      document.querySelector<HTMLElement>('#main h1, .react-page h1')?.focus({ preventScroll: true });
    }
  }, [data]);

  const loadOlder = () => {
    if (!data?.next) return;
    const asked = view;
    setOlder({ busy: true, error: null });
    host.api<AuditPage>(apiQuery(filters, data.next)).then(
      (page) => {
        if (current.current !== asked) return;
        setData((was) => add(was, page));
        setOlder({ busy: false, error: null });
      },
      (e) => { if (current.current === asked) setOlder({ busy: false, error: e }); },
    );
  };

  // change sets some filters; typed ones replace the history entry, a
  // choice adds one.
  const change = (some: Partial<Filters>, typed = false) => {
    const f = { ...filters, ...some };
    if (f.entity !== filters.entity && some.entityID === undefined) f.entityID = '';
    if (JSON.stringify(f) === view) return;
    setFilters(f);
    (typed ? replaceParams : pushParams)({ ...urlParams(f), sel: '' });
  };
  const chooseWhen = (w: string) => {
    setBetween(w === 'between');
    // Between starts from the length that was chosen.
    if (w !== 'between') change({ since: w, until: '' });
    else if (HOURS[filters.since]) change({ since: isoTime(localTime(new Date(Date.now() - HOURS[filters.since] * 3600000).toISOString())) });
  };
  const clear = () => {
    setBetween(false);
    change(filtersFrom(new URLSearchParams()));
  };

  const changes = data?.changes || [];
  const actors = [...new Set(changes.map((c) => c.actor))].sort();
  const sources = [...new Set([...SOURCES, ...changes.map((c) => c.source)])].sort();
  const filtering = Object.values(filters).some(Boolean);
  const one = filters.entityID && data ? objectName(data.objects.get(key(filters.entity, filters.entityID)), data.objects) : '';

  const columns: Column<Change>[] = [
    { label: 'When', className: 'r-col-when', cell: (c) => <Time iso={c.at} /> },
    { label: 'What', cell: (c) => <ObjectCell c={c} objects={data!.objects} /> },
    { label: 'Change', cell: (c) => <>{opText(c)}{opText(c) === 'Changed' ? <div className="sub">{fieldsText(c)}</div> : null}</> },
    { label: 'By', cell: (c) => <span className="r-audit-who">{actorText(c.actor)}</span> },
    { label: 'Source', cell: (c) => <span className="mono">{c.source}</span> },
  ];

  let count = '';
  if (data) {
    const n = changes.length;
    count = n + ' ' + plural(n, 'change', 'changes') + (data.next ? ' so far' : '');
  }

  return (
    <div className="r-page r-audit">
      <Head title="Audit log" sub={data?.hidden.length ? 'Changes to tokens, people and sessions are shown to administrators only' : 'Every change, newest first'} />
      <div className="filters" role="search">
        <div className="field">
          <label htmlFor="f-entity">What</label>
          <select id="f-entity" value={filters.entity} onChange={(e) => change({ entity: e.target.value })}>
            <option value="">anything</option>
            {ENTITIES.filter((x) => admin || !x.admin || x.id === filters.entity).map((x) => <option key={x.id} value={x.id}>{x.many}</option>)}
          </select>
        </div>
        <Segmented legend="Change" name="f-op" options={OPS} value={filters.op} onChange={(op) => change({ op })} />
        <Typed id="f-actor" label="By" placeholder="a name" value={filters.actor} options={actors} onApply={(actor) => change({ actor }, true)} />
        <Typed id="f-source" label="Source" placeholder="any" value={filters.source} options={sources} onApply={(source) => change({ source }, true)} />
        <Segmented legend="Last" name="f-when" options={[...WINDOWS, ['between', 'between…']]} value={between ? 'between' : filters.since} onChange={chooseWhen} />
        {between ? (
          <>
            <Typed id="f-since" label="From" type="datetime-local" value={localTime(filters.since)} onApply={(v) => change({ since: isoTime(v) }, true)} />
            <Typed id="f-until" label="To" type="datetime-local" value={localTime(filters.until)} onApply={(v) => change({ until: isoTime(v) }, true)} />
          </>
        ) : null}
        {filtering ? <button type="button" className="btn" onClick={clear}>Clear filters</button> : null}
      </div>
      {filters.entityID ? (
        <p className="r-quiet">
          Only the {entityLabel(filters.entity)} {one ? <strong>{one}</strong> : 'chosen'}.{' '}
          <button type="button" className="link-btn" onClick={() => change({ entityID: '' })}>Show all</button>
        </p>
      ) : null}
      {error ? <ErrorBox error={error} /> : !data ? <p className="loading" role="status">Reading the audit log…</p> : (
        <>
          <p className="muted" role="status" id="list-count">{count}</p>
          {changes.length ? (
            <Explorer
              key={view}
              host={host}
              caption="Changes"
              rows={changes}
              columns={columns}
              rowKey={(c) => String(c.id)}
              href={(c) => objectHref(data.objects.get(key(c.entity, c.entity_id)))}
              preview={(c) => <Preview c={c} objects={data.objects} filters={filters} onChange={change} />}
              selected={host.query.get('sel') || ''}
            />
          ) : data.next ? null : (
            <p className="r-empty">{filtering ? 'No change matches these filters.' : 'No changes recorded.'}</p>
          )}
          {older.error ? <ErrorBox error={older.error} /> : null}
          {data.next ? (
            <div className="r-actions">
              <button type="button" className="btn" disabled={older.busy} onClick={loadOlder}>
                {older.busy ? 'Reading…' : data.searchedTo ? 'Search further back' : 'Show older changes'}
              </button>
              {data.searchedTo ? <span className="r-quiet">Searched back to <Time iso={data.searchedTo} />.</span> : null}
            </div>
          ) : null}
        </>
      )}
    </div>
  );
}

// Typed is a filter that applies when left, on Enter, or when what is in
// it is one of its suggestions.
function Typed({ id, label, value, onApply, options, placeholder, type = 'text' }: {
  id: string;
  label: string;
  value: string;
  onApply(v: string): void;
  options?: string[];
  placeholder?: string;
  type?: string;
}) {
  const [draft, setDraft] = useState(value);
  useEffect(() => setDraft(value), [value]);
  const apply = (v: string) => { if (v.trim() !== value) onApply(v.trim()); };
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      <input
        id={id}
        type={type}
        value={draft}
        placeholder={placeholder}
        autoComplete="off"
        spellCheck={false}
        list={options ? id + '-list' : undefined}
        onChange={(e) => {
          setDraft(e.target.value);
          // A suggestion picked arrives whole, not as a typed character.
          if (options?.includes(e.target.value) && (e.nativeEvent as InputEvent).inputType !== 'insertText') apply(e.target.value);
        }}
        onBlur={() => apply(draft)}
        onKeyDown={(e) => { if (e.key === 'Enter') apply(draft); }}
      />
      {options ? <datalist id={id + '-list'}>{options.map((o) => <option key={o} value={o} />)}</datalist> : null}
    </div>
  );
}

// ObjectLabel names what a change is about, linked to its page if it has one.
function ObjectLabel({ c, objects, link = true }: { c: Change; objects: Objects; link?: boolean }) {
  const o = objects.get(key(c.entity, c.entity_id));
  const name = objectName(o, objects);
  const href = link ? objectHref(o) : '';
  if (!name) return <span className="muted">a {entityLabel(c.entity)}{c.entity === 'session' || !o?.gone ? '' : ' that is gone'}</span>;
  return href ? <a href={href}>{name}</a> : <>{name}</>;
}

// Kind is what sort of object it is. Sessions that ended are always cleared.
function Kind({ c, o }: { c: Change; o?: AuditObject }) {
  const gone = o?.gone && c.op !== 'delete' && c.entity !== 'session';
  return <>{entityLabel(c.entity)}{c.entity === 'ci' && o?.type ? ', ' + o.type : ''}{gone ? ', since deleted' : ''}</>;
}

function ObjectCell({ c, objects }: { c: Change; objects: Objects }) {
  const o = objects.get(key(c.entity, c.entity_id));
  return (
    <>
      <ObjectLabel c={c} objects={objects} />
      <div className="sub"><Kind c={c} o={o} /></div>
    </>
  );
}

// DiffValue is one side of a field's change: ids as names, a big nested
// value folded.
function DiffValue({ v, objects }: { v: unknown; objects: Objects }): ReactNode {
  const [open, setOpen] = useState(false);
  if (typeof v === 'string' && UUID.test(v)) {
    const o = objects.get(key('ci', v)) || objects.get(key('vlan', v));
    if (o?.name) return <span>{o.name}</span>;
  }
  if (v !== null && typeof v === 'object' && !open && JSON.stringify(v).length > FOLD) {
    return <button type="button" className="link-btn" onClick={() => setOpen(true)}>Show</button>;
  }
  return <Value v={v} />;
}

// blank values aren't drawn: a create sets what a thing has, not what it
// lacks.
const blank = (v: unknown) => v === undefined || v === null || v === '' || (Array.isArray(v) && !v.length)
  || (typeof v === 'object' && v !== null && !Array.isArray(v) && !Object.keys(v).length);

function Preview({ c, objects, filters, onChange }: {
  c: Change;
  objects: Objects;
  filters: Filters;
  onChange(f: Partial<Filters>): void;
}) {
  const o = objects.get(key(c.entity, c.entity_id));
  const diff = c.diff.filter((d) => !blank(d.old) || !blank(d.new));
  return (
    <div className="r-pv" key={c.id}>
      <h2 className="r-pv-name"><ObjectLabel c={c} objects={objects} /></h2>
      <div className="r-pv-sub"><Kind c={c} o={o} /></div>
      <dl className="kv">
        <dt>Change</dt><dd>{opText(c)}</dd>
        <dt>When</dt><dd><Time iso={c.at} /> <span className="muted">(<Time iso={c.at} rel />)</span></dd>
        <dt>By</dt><dd className="value">{actorText(c.actor)}</dd>
        <dt>Source</dt><dd className="mono">{c.source}</dd>
      </dl>
      {diff.length ? (
        <table className="r-diff-table">
          <tbody>
            {diff.map((d, i) => (
              <tr key={i}>
                <th scope="row">{fieldLabel(d.field)}{d.kind ? <div className="r-sub">{d.kind}{d.source && d.source !== c.source ? ', ' + d.source : ''}</div> : null}</th>
                <td>
                  {!blank(d.old) ? <div className="diff-old"><DiffValue v={d.old} objects={objects} /></div> : null}
                  {!blank(d.new) ? <div className="diff-new"><DiffValue v={d.new} objects={objects} /></div> : null}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : null}
      <div className="r-pv-actions">
        {filters.entityID !== c.entity_id ? (
          <button type="button" className="btn btn-small" onClick={() => onChange({ entity: c.entity, entityID: c.entity_id })}>Only this {entityLabel(c.entity)}</button>
        ) : null}
        {filters.actor !== c.actor ? (
          <button type="button" className="btn btn-small" onClick={() => onChange({ actor: c.actor })}>Only by {actorText(c.actor)}</button>
        ) : null}
      </div>
    </div>
  );
}
