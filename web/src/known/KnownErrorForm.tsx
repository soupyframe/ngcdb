// SPDX-License-Identifier: AGPL-3.0-only

// The known error form: #/known-errors/new[?ci=<id>] and
// #/known-errors/<id>/edit. What goes wrong, why, how to get round it,
// how to solve it, and which CIs it affects. A known error is never deleted: set it to
// retired. Written as source "ui".
import { useEffect, useState, type FormEvent } from 'react';
import type { Host } from '../host';
import { Card, Crumbs, ErrorBox, Head } from '../ui/parts';
import { problemsOfError } from '../ciform/fields';
import { TextField, useProblems, useTitle } from '../ipam/form';
import type { CI } from '../ci/model';
import { CIFinder } from '../ui/CIFinder';
import { STATUSES, STATUS_HELP, UI_SOURCE, type KnownError, type Status } from './model';

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const KEYS = new Set(['title', 'status', 'symptoms', 'cause', 'workaround', 'solution', 'problem_ref', 'fix_ref', 'ci_ids']);

export function KnownErrorFormPage({ host }: { host: Host }) {
  const id = host.id;
  const [k, setK] = useState<KnownError | null | undefined>(id ? undefined : null);
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    if (!id || !UUID_RE.test(id)) return;
    host.api<KnownError>('/known-errors/' + id).then(setK, setError);
  }, [host, id]);

  if (id && !UUID_RE.test(id)) {
    return (
      <div className="r-page">
        <Head title="Not a known error id" />
        <p><a href="#/known-errors">Back to the known errors</a></p>
      </div>
    );
  }
  if (error) return <ErrorBox error={error} />;
  if (k === undefined) return <p className="loading" role="status">Loading known error…</p>;
  return <KnownErrorForm host={host} k={k} />;
}

function TextArea({ id, label, value, onChange, error, help, rows = 4 }: {
  id: string;
  label: string;
  value: string;
  onChange(v: string): void;
  error?: string;
  help?: string;
  rows?: number;
}) {
  return (
    <div className="field form-field wide">
      <label htmlFor={id}>{label}</label>
      <textarea id={id} rows={rows} value={value} aria-invalid={error ? true : undefined}
        aria-describedby={[help ? id + '-help' : '', error ? id + '-err' : ''].filter(Boolean).join(' ') || undefined}
        onChange={(e) => onChange(e.target.value)} />
      {help ? <div id={id + '-help'} className="help">{help}</div> : null}
      {error ? <div id={id + '-err'} className="field-error">{error}</div> : null}
    </div>
  );
}

function KnownErrorForm({ host, k }: { host: Host; k: KnownError | null }) {
  const preset = host.query.get('ci') || '';
  const [title, setTitle] = useState(k?.title || '');
  const [status, setStatus] = useState<Status>(k?.status || 'open');
  const [symptoms, setSymptoms] = useState(k?.symptoms || '');
  const [cause, setCause] = useState(k?.cause || '');
  const [workaround, setWorkaround] = useState(k?.workaround || '');
  const [solution, setSolution] = useState(k?.solution || '');
  const [problemRef, setProblemRef] = useState(k?.problem_ref || '');
  const [fixRef, setFixRef] = useState(k?.fix_ref || '');
  const [ciIDs, setCIIDs] = useState<string[]>(k ? k.ci_ids : UUID_RE.test(preset) ? [preset.toLowerCase()] : []);
  const [busy, setBusy] = useState(false);
  const pr = useProblems(KEYS);
  const set = (key: string, f: (x: string) => void) => (x: string) => { f(x); pr.clearKey(key); };

  const pageTitle = k ? 'Edit ' + k.ref : 'New known error';
  useTitle(pageTitle);

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    pr.clear();
    const body = {
      title: title.trim(), status, symptoms: symptoms.trim(), cause: cause.trim(), workaround: workaround.trim(), solution: solution.trim(),
      problem_ref: problemRef.trim(), fix_ref: fixRef.trim(), ci_ids: ciIDs, source: UI_SOURCE,
    };
    if (!body.title) {
      pr.show('Fix these before saving:', ['title: say what goes wrong, in a line']);
      return;
    }
    setBusy(true);
    try {
      const saved = k
        ? await host.api<KnownError>('/known-errors/' + k.id, { method: 'PATCH', body })
        : await host.api<KnownError>('/known-errors', { method: 'POST', body });
      host.go('#/known-errors?' + new URLSearchParams({ view: saved.status === 'retired' ? 'retired' : '', sel: saved.id }),
        (k ? 'Saved ' : 'Recorded ') + saved.ref + '.');
    } catch (e) {
      setBusy(false);
      pr.show(k ? 'Not saved:' : 'Not recorded:', problemsOfError(e));
    }
  };

  const back = k ? '#/known-errors?sel=' + k.id : '#/known-errors';
  return (
    <div className="r-page r-ke-form">
      <Crumbs trail={[
        ['Known errors', '#/known-errors'],
        ...(k ? [[k.ref, back], ['Edit', null]] as [string, string | null][] : [['New', null]] as [string, string | null][]),
      ]} />
      <Head title={pageTitle} sub={k ? k.title : 'A problem with a known cause or workaround'} />
      <form className="r-form" noValidate onSubmit={submit}>
        {pr.summaryBox}
        <Card title="What goes wrong, and what to do">
          <div className="form-grid">
            <TextField id="ke-title" label="Title" value={title} onChange={set('title', setTitle)} error={pr.err('title')}
              placeholder="Backups time out after the storage upgrade" />
            <div className="field form-field">
              <label htmlFor="ke-status">Status</label>
              <select id="ke-status" value={status} aria-describedby="ke-status-help"
                onChange={(e) => { setStatus(e.target.value as Status); pr.clearKey('status'); }}>
                {STATUSES.map(([v, label]) => <option key={v} value={v}>{label}</option>)}
              </select>
              <div id="ke-status-help" className="help">{STATUS_HELP[status]}</div>
              {pr.err('status') ? <div className="field-error">{pr.err('status')}</div> : null}
            </div>
            <TextArea id="ke-symptoms" label="Symptoms" value={symptoms} onChange={set('symptoms', setSymptoms)} error={pr.err('symptoms')}
              help="What people see: messages, alerts, what stops working." />
            <TextArea id="ke-cause" label="Cause" value={cause} onChange={set('cause', setCause)} error={pr.err('cause')}
              help="The root cause, as far as it is known." rows={3} />
            <TextArea id="ke-workaround" label="Workaround" value={workaround} onChange={set('workaround', setWorkaround)} error={pr.err('workaround')}
              help="How to get round it until it is solved. Shown first." />
            <TextArea id="ke-solution" label="Solution" value={solution} onChange={set('solution', setSolution)} error={pr.err('solution')}
              help="How to solve it for good, once known. Kept after it is fixed." />
          </div>
        </Card>
        <Card title="Affected CIs">
          <CIPicker host={host} value={ciIDs} onChange={(v) => { setCIIDs(v); pr.clearKey('ci_ids'); }} error={pr.err('ci_ids')} />
        </Card>
        <Card title="References">
          <div className="form-grid">
            <TextField id="ke-problem" label="Problem" value={problemRef} onChange={set('problem_ref', setProblemRef)} error={pr.err('problem_ref')}
              placeholder="PRB-1001" mono help="The problem in the ITSM tool, if there is one." />
            <TextField id="ke-fix" label="Fixed by" value={fixRef} onChange={set('fix_ref', setFixRef)} error={pr.err('fix_ref')}
              placeholder="CR-000042" mono help="The change that fixes it." />
          </div>
        </Card>
        <div className="form-actions">
          <button type="submit" className="btn btn-primary" disabled={busy}>{busy ? 'Saving…' : k ? 'Save changes' : 'Record known error'}</button>
          <a className="btn" href={back}>Cancel</a>
        </div>
      </form>
    </div>
  );
}

// CIPicker chooses several CIs: the chosen ones, each with Remove, and the
// shared CIFinder to add more (a whole component with its parts too).
export function CIPicker({ host, value, onChange, error }: {
  host: Host;
  value: string[];
  onChange(ids: string[]): void;
  error?: string;
}) {
  const [all, setAll] = useState<CI[] | null>(null);
  useEffect(() => {
    let live = true;
    host.cis<CI>().then((r) => { if (live) setAll(r.cis); }, () => {});
    return () => { live = false; };
  }, [host]);
  const byID = new Map((all || []).map((c) => [c.id, c]));
  const chosen = new Set(value);
  return (
    <div className="ke-picker">
      {value.length ? (
        <ul className="ke-chosen" aria-label="Affected CIs">
          {value.map((id) => {
            const c = byID.get(id);
            return (
              <li key={id}>
                {c ? <a href={'#/cis/' + id}>{c.name}</a> : <span className="mono">{id}</span>}
                {c ? <span className="r-sub"> {c.type}{c.status !== 'active' ? ', ' + c.status : ''}</span> : null}
                <button type="button" className="link-btn" aria-label={'Remove ' + (c?.name || id)}
                  onClick={() => onChange(value.filter((x) => x !== id))}>Remove</button>
              </li>
            );
          })}
        </ul>
      ) : <p className="r-empty">No CIs yet.</p>}
      <CIFinder host={host} idPrefix="ke-ci" chosen={chosen} error={error}
        onAdd={(items) => onChange([...value, ...items.map((f) => f.id).filter((id) => !chosen.has(id))])} />
    </div>
  );
}
