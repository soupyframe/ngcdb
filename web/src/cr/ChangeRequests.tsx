// SPDX-License-Identifier: AGPL-3.0-only

// Change requests (#/change-requests?view=&q=&sel=): the work planned on
// production and why. Open ones by default (draft to in progress); those
// awaiting approval, ended ones, or all. The preview moves one along its
// lifecycle: submit, approve or reject, start, then succeeded or failed.
import { useEffect, useMemo, useState } from 'react';
import { Explorer, type Column } from '../Explorer';
import { Dash, Segmented, Time, actorText } from '../format';
import { replaceParams, type Host } from '../host';
import { Count, ErrorBox, Head } from '../ui/parts';
import { problemsOfError } from '../ciform/fields';
import { FilterBar, History, countText, useFilter, useNames } from '../ipam/parts';
import type { CI } from '../ci/model';
import {
  LEVELS, UI_SOURCE, VIEWS, inView, listPath, movesOf, outageLabel, statusLabel, viewOf, windowText,
  type ChangeRequest, type Move, type View,
} from './model';

export const CR_SUB = 'Work planned on production, why, and the CIs it touches';

export function CRStatus({ status }: { status: string }) {
  return <span className={'r-status r-status-cr-' + status}>{statusLabel(status)}</span>;
}

export function ChangeRequests({ host }: { host: Host }) {
  const [view, setView] = useState<View>(viewOf(host.query.get('view')));
  const [rows, setRows] = useState<ChangeRequest[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [reload, setReload] = useState(0);

  useEffect(() => {
    document.title = 'Change requests · ngcdb';
    let live = true;
    host.api<ChangeRequest[]>(listPath(view)).then((r) => { if (live) setRows(r || []); }, (e) => { if (live) setError(e); });
    return () => { live = false; };
  }, [host, view, reload]);
  useEffect(() => {
    if (rows) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
  }, [rows !== null]);

  const text = useMemo(() => (c: ChangeRequest) =>
    [c.ref, c.title, c.description, c.requester, c.implementer, c.manager, statusLabel(c.status), ...c.cis.map((x) => x.name)].join('\n'), []);
  const f = useFilter(host, rows || [], text);
  const names = useNames(host);

  const choose = (v: View) => {
    setView(v);
    setRows(null);
    replaceParams({ view: v === 'open' ? '' : v, sel: '' });
  };

  const columns: Column<ChangeRequest>[] = [
    { label: 'Ref', cell: (c) => <span className="mono">{c.ref}</span> },
    { label: 'Title', cell: (c) => c.title },
    { label: 'Status', cell: (c) => <CRStatus status={c.status} /> },
    { label: 'Planned', cell: (c) => (c.planned_start ? <Time iso={c.planned_start} /> : <Dash />) },
    { label: 'Risk', cell: (c) => <Level v={c.risk} /> },
    { label: 'CIs', num: true, cell: (c) => (c.cis.length ? String(c.cis.length) : <Dash />) },
  ];

  return (
    <div className="r-page r-cr">
      <Head title="Change requests" sub={CR_SUB} primary={<a className="btn btn-primary" href="#/change-requests/new">New change request</a>} />
      <Segmented legend="Show" name="cr-view" options={VIEWS} value={view} onChange={choose} />
      {error ? <ErrorBox error={error} /> : !rows ? (
        <p className="loading" role="status">Loading change requests…</p>
      ) : rows.length === 0 ? (
        <p className="r-empty">
          {view === 'open' ? 'No open change requests.' : 'None.'} <a href="#/change-requests/new">Raise one</a>.
        </p>
      ) : (
        <>
          <FilterBar value={f.value} onChange={f.setValue} label="change requests"
            count={countText(f.shown.length, rows.length, 'change request', 'change requests', f.filtering)} />
          <Explorer
            host={host}
            caption="Change requests"
            rows={f.shown}
            columns={columns}
            rowKey={(c) => c.id}
            preview={(c) => <Preview host={host} id={c.id} names={names} onMoved={(m) => {
              // One that leaves the view stays in sight under All.
              if (!inView(view, m.status)) {
                setView('all');
                replaceParams({ view: 'all', sel: m.id });
              }
              setReload((n) => n + 1);
            }} />}
            selected={host.query.get('sel') || ''}
          />
        </>
      )}
    </div>
  );
}

function Level({ v }: { v: string }) {
  const label = LEVELS.find(([x]) => x === v)?.[1] || v;
  return <span className={'r-level r-level-' + v}>{label}</span>;
}

// Preview loads the change request itself, for its conflicts.
function Preview({ host, id, names, onMoved }: {
  host: Host;
  id: string;
  names: Map<string, CI> | null;
  onMoved(c: ChangeRequest): void;
}) {
  const [c, setC] = useState<ChangeRequest | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [note, setNote] = useState('');
  const [busy, setBusy] = useState(false);
  const [problems, setProblems] = useState<string[]>([]);
  const [version, setVersion] = useState(0);
  useEffect(() => {
    let live = true;
    host.api<ChangeRequest>('/change-requests/' + id).then((r) => { if (live) setC(r); }, (e) => { if (live) setError(e); });
    return () => { live = false; };
  }, [host, id]);
  if (error) return <ErrorBox error={error} />;
  if (!c) return <p className="loading" role="status">Loading…</p>;

  const moves = movesOf(c);
  const takesNote = moves.some((m) => m.note);
  const move = async (m: Move) => {
    if (m.note === 'required' && !note.trim()) {
      setProblems(['Say what went wrong in the note first.']);
      return;
    }
    if (m.to === 'cancelled' && !(await host.ask({
      title: 'Cancel ' + c.ref + '?',
      body: 'It stays in ngcdb with its history but will not go ahead. This cannot be undone.',
      confirmLabel: 'Cancel change',
      danger: true,
    }))) return;
    setBusy(true);
    setProblems([]);
    try {
      const next = await host.api<ChangeRequest>('/change-requests/' + c.id + '/transition', {
        method: 'POST', body: { to: m.to, note: m.note ? note.trim() : '', source: UI_SOURCE },
      });
      setC(next);
      setNote('');
      setVersion((v) => v + 1);
      onMoved(next);
    } catch (e) {
      setProblems(problemsOfError(e));
    } finally {
      setBusy(false);
    }
  };

  const text = (label: string, v: string) => (v ? (
    <section className="r-ke-text">
      <h3 className="r-pv-h">{label}</h3>
      <p>{v}</p>
    </section>
  ) : null);
  const conflicts = c.conflicts || [];
  return (
    <div className="r-pv" key={c.id}>
      <h2 className="r-pv-name"><span className="mono">{c.ref}</span> {c.title}</h2>
      <div className="r-pv-actions">
        <a className="btn btn-small" href={'#/change-requests/' + c.id + '/edit'}>Edit</a>
        <CRStatus status={c.status} />
      </div>
      {c.status === 'submitted' ? (
        <p className="r-cr-await">Awaiting approval by {c.manager || 'the manager'} ({[c.risk === 'high' ? 'high risk' : '', c.impact === 'high' ? 'high impact' : ''].filter(Boolean).join(', ') || 'no longer high risk or impact'}).</p>
      ) : null}
      {conflicts.length ? (
        <div className="r-cr-conflicts" role="note">
          <strong>Overlaps {conflicts.length === 1 ? 'another change' : conflicts.length + ' other changes'}</strong>
          <ul>
            {conflicts.map((x) => (
              <li key={x.id}>
                <a href={'#/change-requests?view=all&sel=' + x.id}>{x.ref} {x.title}</a>{' '}
                <span className="r-sub">{statusLabel(x.status)}, {windowText(x.planned_start, x.planned_end)}, on {x.ci_ids.map((i) => c.cis.find((y) => y.ci_id === i)?.name || names?.get(i)?.name || 'a CI').join(', ')}</span>
              </li>
            ))}
          </ul>
        </div>
      ) : null}
      {moves.length ? (
        <div className="r-cr-moves">
          {takesNote ? (
            <div className="field form-field wide">
              <label htmlFor="cr-note">Note</label>
              <textarea id="cr-note" rows={2} value={note} onChange={(e) => setNote(e.target.value)} aria-describedby="cr-note-help" />
              <div id="cr-note-help" className="help">The reason for a decision, or how the work went. Needed if it failed.</div>
            </div>
          ) : null}
          <div className="r-cr-buttons">
            {moves.map((m) => (
              <button key={m.to} type="button" disabled={busy}
                className={'btn btn-small' + (m.primary ? ' btn-primary' : m.danger ? ' btn-danger-quiet' : '')}
                onClick={() => move(m)}>{m.label}</button>
            ))}
          </div>
          {problems.length ? <div className="field-error" role="alert">{problems.join(' ')}</div> : null}
        </div>
      ) : null}
      <dl className="kv">
        <dt>Planned</dt><dd>{windowText(c.planned_start, c.planned_end)}</dd>
        <dt>Risk</dt><dd><Level v={c.risk} /></dd>
        <dt>Impact</dt><dd><Level v={c.impact} /></dd>
        <dt>Requester</dt><dd>{c.requester || <Dash />}</dd>
        {c.implementer ? [<dt key="i:k">Implementer</dt>, <dd key="i:v">{c.implementer}</dd>] : null}
        {c.manager ? [<dt key="m:k">Manager</dt>, <dd key="m:v">{c.manager}</dd>] : null}
        {c.decided_at ? [
          <dt key="d:k">{c.status === 'rejected' ? 'Rejected' : 'Approved'}</dt>,
          <dd key="d:v">{c.pre_approved ? 'Pre-approved (risk and impact below high)' : actorText(c.decided_by)}, <Time iso={c.decided_at} rel />{c.decision_note && !c.pre_approved ? ': ' + c.decision_note : ''}</dd>,
        ] : null}
        {c.started_at ? [<dt key="s:k">Started</dt>, <dd key="s:v"><Time iso={c.started_at} /></dd>] : null}
        {c.ended_at ? [<dt key="e:k">Ended</dt>, <dd key="e:v"><Time iso={c.ended_at} /></dd>] : null}
      </dl>
      {text('Outcome', c.outcome)}
      {text('What and why', c.description)}
      {text('Backout plan', c.backout_plan)}
      <h3 className="r-pv-h">CIs it touches{c.cis.length ? <Count n={c.cis.length} /> : null}</h3>
      {c.cis.length ? (
        <ul className="r-ke-cis">
          {c.cis.map((x) => (
            <li key={x.ci_id}>
              <a href={'#/cis/' + x.ci_id}>{x.name}</a> <span className="r-sub">{x.type}{x.status !== 'active' ? ', ' + x.status : ''}{x.via ? ', part of ' + (c.cis.find((y) => y.ci_id === x.via)?.name || 'a component') : ''}</span>{' '}
              <span className={'r-outage r-outage-' + x.outage}>{outageLabel(x.outage)}</span>
            </li>
          ))}
        </ul>
      ) : <p className="r-empty">No CIs named yet.</p>}
      <History key={version} host={host} path={'/change-requests/' + c.id} show={(field, v) => showField(field, v, names)} />
    </div>
  );
}

// showField reads a history value: CIs by name with their outage, statuses
// by label.
function showField(field: string, v: unknown, names: Map<string, CI> | null): string {
  if (field === 'cis' && Array.isArray(v)) {
    if (!v.length) return 'none';
    return v.map((x: { ci_id: string; outage: string }) => (names?.get(x.ci_id)?.name || 'a CI') + ' (' + outageLabel(x.outage).toLowerCase() + ')').join(', ');
  }
  if (field === 'status' && typeof v === 'string') return statusLabel(v);
  if (v === null) return 'none';
  return typeof v === 'string' ? v : JSON.stringify(v);
}
