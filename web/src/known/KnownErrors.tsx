// SPDX-License-Identifier: AGPL-3.0-only

// Known errors (#/known-errors?view=&q=&sel=): the team's knowledge base.
// What goes wrong, how to get round it or solve it, and which CIs it
// affects? All but retired ones by default (fixed ones keep their
// solution); unresolved ones, retired ones, or all.
import { useEffect, useMemo, useState } from 'react';
import { Explorer, type Column } from '../Explorer';
import { Segmented, Time } from '../format';
import { replaceParams, type Host } from '../host';
import { Count, ErrorBox, Head, StatusBadge } from '../ui/parts';
import { FilterBar, History, countText, useFilter, useNames } from '../ipam/parts';
import type { CI } from '../ci/model';
import { VIEWS, listPath, statusLabel, viewOf, type KnownError, type View } from './model';

export const KNOWN_SUB = 'Problems with a known cause, workaround or solution, and the CIs they affect';

export function KnownErrors({ host }: { host: Host }) {
  const [view, setView] = useState<View>(viewOf(host.query.get('view')));
  const [rows, setRows] = useState<KnownError[] | null>(null);
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    document.title = 'Known errors · ngcdb';
    let live = true;
    setRows(null);
    host.api<KnownError[]>(listPath(view)).then((r) => { if (live) setRows(r || []); }, (e) => { if (live) setError(e); });
    return () => { live = false; };
  }, [host, view]);
  useEffect(() => {
    if (rows) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
  }, [rows !== null]);

  const text = useMemo(() => (k: KnownError) =>
    [k.ref, k.title, k.symptoms, k.cause, k.workaround, k.solution, k.problem_ref, k.fix_ref, ...k.cis.map((c) => c.name)].join('\n'), []);
  const f = useFilter(host, rows || [], text);
  const names = useNames(host);

  const choose = (v: View) => {
    setView(v);
    replaceParams({ view: v === 'current' ? '' : v, sel: '' });
  };

  const columns: Column<KnownError>[] = [
    // The preview takes most of the width (reading), so the list keeps
    // what picks a row; the affected CIs and the times are in the preview.
    { label: 'Ref', className: 'r-nowrap', cell: (k) => <span className="mono">{k.ref}</span> },
    { label: 'Title', cell: (k) => k.title },
    { label: 'Status', cell: (k) => <StatusBadge status={k.status} /> },
  ];

  return (
    <div className="r-page r-known">
      <Head title="Known errors" sub={KNOWN_SUB} primary={<a className="btn btn-primary" href="#/known-errors/new">New known error</a>} />
      <Segmented legend="Show" name="ke-view" options={VIEWS} value={view} onChange={choose} />
      {error ? <ErrorBox error={error} /> : !rows ? (
        <p className="loading" role="status">Loading known errors…</p>
      ) : rows.length === 0 ? (
        <p className="r-empty">
          {view === 'current' ? 'No known errors yet.' : 'None.'} <a href="#/known-errors/new">Record one</a>.
        </p>
      ) : (
        <>
          <FilterBar value={f.value} onChange={f.setValue} label="known errors"
            count={countText(f.shown.length, rows.length, 'known error', 'known errors', f.filtering)} />
          <Explorer
            host={host}
            caption="Known errors"
            rows={f.shown}
            columns={columns}
            rowKey={(k) => k.id}
            preview={(k) => <Preview host={host} k={k} names={names} />}
            selected={host.query.get('sel') || ''}
            reading
          />
        </>
      )}
    </div>
  );
}

function Preview({ host, k, names }: { host: Host; k: KnownError; names: Map<string, CI> | null }) {
  const text = (label: string, v: string) => (v ? (
    <section className="r-ke-text">
      <h3 className="r-pv-h">{label}</h3>
      <p>{v}</p>
    </section>
  ) : null);
  return (
    <div className="r-pv" key={k.id}>
      <h2 className="r-pv-name"><span className="mono">{k.ref}</span> {k.title}</h2>
      <div className="r-pv-actions">
        <a className="btn btn-primary btn-small" href={'#/known-errors/' + k.id + '/edit'}>Edit</a>
        <StatusBadge status={k.status} />
      </div>
      {text('Workaround', k.workaround)}
      {text('Solution', k.solution)}
      {text('Symptoms', k.symptoms)}
      {text('Cause', k.cause)}
      <dl className="kv">
        {k.problem_ref ? [<dt key="p:k">Problem</dt>, <dd key="p:v">{k.problem_ref}</dd>] : null}
        {k.fix_ref ? [<dt key="f:k">Fixed by</dt>, <dd key="f:v">{k.fix_ref}</dd>] : null}
        <dt>Recorded</dt><dd><Time iso={k.created_at} rel /></dd>
        <dt>Updated</dt><dd><Time iso={k.updated_at} rel /></dd>
      </dl>
      <h3 className="r-pv-h">Affected CIs{k.cis.length ? <Count n={k.cis.length} /> : null}</h3>
      {k.cis.length ? (
        <ul className="r-ke-cis">
          {k.cis.map((c) => (
            <li key={c.id}>
              <a href={'#/cis/' + c.id}>{c.name}</a> <span className="r-sub">{c.type}{c.status !== 'active' ? ', ' + c.status : ''}</span>
            </li>
          ))}
        </ul>
      ) : <p className="r-empty">No CIs named.</p>}
      <History host={host} path={'/known-errors/' + k.id} show={(field, v) => showField(field, v, names)} />
    </div>
  );
}

// showField reads a history value: CI ids as names, statuses by label.
function showField(field: string, v: unknown, names: Map<string, CI> | null): string {
  if (field === 'ci_ids' && Array.isArray(v)) {
    if (!v.length) return 'none';
    return v.map((id) => names?.get(String(id))?.name || 'a CI').join(', ');
  }
  if (field === 'status' && typeof v === 'string') return statusLabel(v);
  return typeof v === 'string' ? v : JSON.stringify(v);
}
