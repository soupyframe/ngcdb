// SPDX-License-Identifier: AGPL-3.0-only

// The ingest runs page (#/ingest): every collector run, newest first, with
// a status filter, a text filter and a preview of the selected run.
import { useEffect, useMemo, useRef, useState } from 'react';
import { Explorer, type Column } from './Explorer';
import { Dash, KV, PageHead, Segmented, Time, plural, scalarText } from './format';
import { pushParams, replaceParams, type Host } from './host';

// IngestRun is GET /api/ingest-runs' row (internal/store.IngestRun).
// counts, errors and unresolved are what the run stored, so each is
// checked before use.
interface IngestRun {
  id: string;
  source: string;
  actor: string;
  mode: string;
  scope: unknown;
  status: string;
  started_at: string;
  finished_at?: string;
  counts: Record<string, number> | null;
  errors: ItemError[] | null;
  unresolved: Unresolved[] | null;
  error?: string;
}

interface ItemError {
  index: number;
  edge?: number | null;
  error: string;
  details?: string[];
}

interface Unresolved {
  index: number;
  edge: number;
  relationship: string;
  type: string;
  name?: string;
  address?: string;
  match?: unknown;
  reason: string;
  candidates?: string[];
}

const RUN_STATUSES = ['running', 'succeeded', 'partial', 'failed'] as const;
type Status = (typeof RUN_STATUSES)[number] | '';
const LIMIT = 200;
const LISTED = 50; // failed items and unresolved edges listed in a preview

const REASONS: Record<string, string> = {
  no_ci: 'no CI uses the address',
  no_target: 'nothing matching there',
  ambiguous: 'more than one match',
};

function scopeLine(scope: unknown): string {
  if (scope === null || scope === undefined) return '';
  if (typeof scope !== 'object' || Array.isArray(scope)) return JSON.stringify(scope);
  return Object.entries(scope).map(([k, v]) => k + '=' + scalarText(v)).join(' ');
}

// COUNT_ORDER lists a run's counts as the run happened: what came in, what
// it did to CIs, then edges and packages. Counts not listed follow.
const COUNT_ORDER = [
  'received', 'created', 'updated', 'unchanged', 'skipped', 'failed', 'revived', 'stale',
  'relationships_created', 'relationships_updated', 'relationships_deleted', 'relationships_unresolved',
  'packages_added', 'packages_removed',
];

function orderedCounts(c: IngestRun['counts']): [string, number][] {
  if (!c || typeof c !== 'object') return [];
  const rank = (k: string) => { const i = COUNT_ORDER.indexOf(k); return i < 0 ? COUNT_ORDER.length : i; };
  return Object.entries(c).filter(([, v]) => v).sort(([a], [b]) => rank(a) - rank(b) || a.localeCompare(b));
}

// ScopeView shows a run's scope as one "key value" row per key, the way a
// collector names what it reports on (a host, a cluster); anything that is
// not an object is shown as JSON.
function ScopeView({ scope }: { scope: unknown }) {
  if (scope === null || scope === undefined) return <span className="muted">none</span>;
  if (typeof scope !== 'object' || Array.isArray(scope)) return <code>{JSON.stringify(scope)}</code>;
  const entries = Object.entries(scope);
  if (!entries.length) return <span className="muted">the whole source</span>;
  return (
    <>
      {entries.map(([k, v]) => (
        <div key={k}><span className="muted">{k}</span> <span className="mono">{scalarText(v)}</span></div>
      ))}
    </>
  );
}

function duration(run: IngestRun): string {
  if (!run.finished_at) return '';
  const ms = new Date(run.finished_at).getTime() - new Date(run.started_at).getTime();
  if (!Number.isFinite(ms) || ms < 0) return '';
  return ms < 1000 ? ms + ' ms' : ms < 60000 ? (ms / 1000).toFixed(1) + ' s' : Math.round(ms / 60000) + ' min';
}

function countsLine(c: IngestRun['counts']): string {
  if (!c || typeof c !== 'object') return '';
  const bits = [(c.received || 0) + plural(c.received || 0, ' item', ' items')];
  for (const [k, label] of [['created', 'new'], ['updated', 'changed'], ['stale', 'stale'], ['revived', 'revived'], ['failed', 'failed']]) {
    if (c[k]) bits.push(c[k] + ' ' + label);
  }
  return bits.join(', ');
}

function asList<T>(v: T[] | null | undefined): T[] {
  return Array.isArray(v) ? v : [];
}

function StatusBadge({ status }: { status: string }) {
  return <span className={'badge run-' + status}>{status}</span>;
}

function RunPreview({ run }: { run: IngestRun }) {
  const counts = orderedCounts(run.counts);
  const errors = asList(run.errors);
  const unresolved = asList(run.unresolved);
  const more = (n: number) => n > LISTED
    ? <p className="muted">{n - LISTED} more in GET /api/ingest-runs/{run.id}</p>
    : null;
  return (
    <>
      <h2><span className="mono">{run.source}</span> <StatusBadge status={run.status} /></h2>
      <KV pairs={[
        ['Mode', run.mode],
        ['Scope', <ScopeView scope={run.scope} />],
        ['Sent by', <span className="mono">{run.actor}</span>],
        ['Started', <Time iso={run.started_at} />],
        ['Finished', run.finished_at ? <Time iso={run.finished_at} /> : 'not yet'],
        ['Took', duration(run)],
        ['Run ID', <code>{run.id}</code>],
      ]} />
      {run.error ? <div className="error-box"><strong>Rolled back: </strong>{run.error}</div> : null}
      <h3>Counts</h3>
      {counts.length
        ? <KV pairs={counts.map(([k, v]) => [k.replace(/_/g, ' '), String(v)])} />
        : <p className="muted">Nothing counted.</p>}
      {errors.length ? (
        <>
          <h3>{errors.length} failed {plural(errors.length, 'item or edge', 'items or edges')}</h3>
          <ul className="pv-list">
            {errors.slice(0, LISTED).map((e, i) => (
              <li key={i}>
                <span className="schema-key">item {e.index}{e.edge !== undefined && e.edge !== null ? ', edge ' + e.edge : ''}</span> {e.error}
                {e.details?.length ? <ul>{e.details.map((d, j) => <li key={j} className="muted">{d}</li>)}</ul> : null}
              </li>
            ))}
          </ul>
          {more(errors.length)}
        </>
      ) : null}
      {unresolved.length ? (
        <>
          <h3>{unresolved.length} unknown {plural(unresolved.length, 'dependency', 'dependencies')}</h3>
          <p className="muted">Edges given by address or name that found no single target. Not errors; nothing was written for them.</p>
          <ul className="pv-list">
            {unresolved.slice(0, LISTED).map((u, i) => (
              <li key={i}>
                <span className="schema-key">item {u.index}, edge {u.edge}</span>{' '}
                <span className="mono">
                  {u.relationship} {u.type}{u.name ? ' named ' + u.name : ' at ' + u.address}{u.match ? ' with ' + scopeLine(u.match) : ''}
                </span>
                : {REASONS[u.reason] || u.reason}
                {u.candidates?.length ? <div className="sub">{u.candidates.join(', ')}</div> : null}
              </li>
            ))}
          </ul>
          {more(unresolved.length)}
        </>
      ) : null}
    </>
  );
}

const columns: Column<IngestRun>[] = [
  { label: 'Started', cell: (r) => <Time iso={r.started_at} rel /> },
  { label: 'Source', cell: (r) => <><span className="mono">{r.source}</span><div className="sub">{scopeLine(r.scope)}</div></> },
  { label: 'Mode', cell: (r) => r.mode },
  { label: 'Status', cell: (r) => <StatusBadge status={r.status} /> },
  { label: 'Result', cell: (r) => countsLine(r.counts) || <Dash /> },
  { label: 'Took', num: true, cell: (r) => duration(r) || <Dash /> },
];

function haystack(r: IngestRun): string {
  return [r.source, r.status, r.mode, r.actor, scopeLine(r.scope), r.error].join('\n').toLowerCase();
}

function initialStatus(q: URLSearchParams): Status {
  const s = q.get('status') || '';
  return (RUN_STATUSES as readonly string[]).includes(s) ? (s as Status) : '';
}

export function IngestRuns({ host }: { host: Host }) {
  const [status, setStatus] = useState<Status>(() => initialStatus(host.query));
  const [runs, setRuns] = useState<IngestRun[] | null>(null);
  const [error, setError] = useState('');
  const [text, setText] = useState(() => host.query.get('q') || '');
  const [needle, setNeedle] = useState(text.trim().toLowerCase());
  const focused = useRef(false);

  useEffect(() => {
    document.title = 'Ingest runs · ngcdb';
  }, []);

  // Load the runs for the status; a newer load wins over a slower older one.
  useEffect(() => {
    let live = true;
    setError('');
    const params = new URLSearchParams({ limit: String(LIMIT) });
    if (status) params.set('status', status);
    host.api<IngestRun[]>('/ingest-runs?' + params).then(
      (list) => { if (live) setRuns(list); },
      (e: Error) => { if (live) setError(e.message); },
    );
    return () => { live = false; };
  }, [host, status]);

  // Focus the heading once the first answer is drawn, as the shell does
  // for its pages, so keyboard and screen reader users land on it.
  useEffect(() => {
    if (runs && !focused.current) {
      focused.current = true;
      document.querySelector<HTMLElement>('#main h1')?.focus({ preventScroll: true });
    }
  }, [runs]);

  // The filter waits for a pause in typing before narrowing the list.
  useEffect(() => {
    const t = setTimeout(() => {
      setNeedle(text.trim().toLowerCase());
      replaceParams({ q: text.trim() });
    }, 120);
    return () => clearTimeout(t);
  }, [text]);

  const hay = useMemo(() => new Map((runs || []).map((r) => [r, haystack(r)])), [runs]);
  const shown = useMemo(() => (runs && needle ? runs.filter((r) => hay.get(r)!.includes(needle)) : runs || []), [runs, hay, needle]);

  const changeStatus = (s: Status) => {
    setStatus(s);
    pushParams({ status: s, sel: '' });
  };

  const note = runs && runs.length >= LIMIT ? ` (the latest ${LIMIT})` : '';
  const count = !runs ? '' : needle
    ? `${shown.length} of ${runs.length} runs match${note}`
    : `${runs.length} ${plural(runs.length, 'run', 'runs')}${note}`;

  return (
    <>
      <PageHead
        title="Ingest runs"
        sub="Every collector run, newest first. A partial run had items or edges that failed on their own; a failed run was rolled back."
      />
      <div className="filters" role="search">
        <Segmented<Status>
          legend="Status"
          name="f-run-status"
          options={[['', 'any'], ...RUN_STATUSES.map((s): [Status, string] => [s, s])]}
          value={status}
          onChange={changeStatus}
        />
        <div className="field grow">
          <label htmlFor="f-q">Filter</label>
          <input id="f-q" type="search" placeholder="Filter this list" autoComplete="off" value={text}
            aria-describedby="list-count" onChange={(e) => setText(e.target.value)} />
        </div>
      </div>
      {error ? (
        <div className="error-box" role="alert"><strong>Could not load the ingest runs. </strong>{error}</div>
      ) : !runs ? (
        <p className="loading" role="status">Loading ingest runs…</p>
      ) : (
        <>
          <p className="muted" role="status" id="list-count">{count}</p>
          <Explorer
            // A new status is a new list: start its selection afresh.
            key={status}
            host={host}
            caption="Ingest runs"
            rows={shown}
            columns={columns}
            rowKey={(r) => r.id}
            preview={(r) => <RunPreview run={r} />}
            selected={host.query.get('sel') || ''}
          />
        </>
      )}
    </>
  );
}
