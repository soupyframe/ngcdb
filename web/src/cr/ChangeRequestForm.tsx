// SPDX-License-Identifier: AGPL-3.0-only

// The change request form: #/change-requests/new[?ci=<id>] and
// #/change-requests/<id>/edit. What is being done and why, when, by whom,
// how risky, how to back out, and the CIs it touches, each with the outage
// it expects. ngcdb's impact answer lists what else those CIs reach, to
// add; a whole component can be picked with its parts (CIFinder); other
// changes on the same CIs in an overlapping window are shown as you plan. The status moves only from the list's preview (or "Save and
// submit" here). Written as source "ui".
import { useEffect, useState, type FormEvent } from 'react';
import type { Host } from '../host';
import { Card, Crumbs, ErrorBox, Head } from '../ui/parts';
import { problemsOfError } from '../ciform/fields';
import { TextField, useProblems, useTitle } from '../ipam/form';
import type { CI } from '../ci/model';
import type { ImpactResponse } from '../impact';
import { CIFinder } from '../ui/CIFinder';
import { typeLabel, type CIType } from '../schema';
import {
  LEVELS, OUTAGES, UI_SOURCE, fromLocalInput, statusLabel, toLocalInput, windowText,
  type ChangeRequest, type Conflict, type Level, type Outage,
} from './model';

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const KEYS = new Set(['title', 'description', 'requester', 'implementer', 'manager', 'risk', 'impact', 'backout_plan',
  'planned_start', 'planned_end', 'cis']);

interface Picked { ci_id: string; outage: Outage; via?: string }

export function ChangeRequestFormPage({ host }: { host: Host }) {
  const id = host.id;
  const [c, setC] = useState<ChangeRequest | null | undefined>(id ? undefined : null);
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    if (!id || !UUID_RE.test(id)) return;
    host.api<ChangeRequest>('/change-requests/' + id).then(setC, setError);
  }, [host, id]);

  if (id && !UUID_RE.test(id)) {
    return (
      <div className="r-page">
        <Head title="Not a change request id" />
        <p><a href="#/change-requests">Back to the change requests</a></p>
      </div>
    );
  }
  if (error) return <ErrorBox error={error} />;
  if (c === undefined) return <p className="loading" role="status">Loading change request…</p>;
  return <ChangeRequestForm host={host} c={c} />;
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

function Select<T extends string>({ id, label, value, options, onChange, help, error }: {
  id: string;
  label: string;
  value: T;
  options: [T, string][];
  onChange(v: T): void;
  help?: string;
  error?: string;
}) {
  return (
    <div className="field form-field">
      <label htmlFor={id}>{label}</label>
      <select id={id} value={value} aria-describedby={help ? id + '-help' : undefined} onChange={(e) => onChange(e.target.value as T)}>
        {options.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
      </select>
      {help ? <div id={id + '-help'} className="help">{help}</div> : null}
      {error ? <div className="field-error">{error}</div> : null}
    </div>
  );
}

function ChangeRequestForm({ host, c }: { host: Host; c: ChangeRequest | null }) {
  const preset = host.query.get('ci') || '';
  const [title, setTitle] = useState(c?.title || '');
  const [description, setDescription] = useState(c?.description || '');
  const [requester, setRequester] = useState(c?.requester || '');
  const [implementer, setImplementer] = useState(c?.implementer || '');
  const [manager, setManager] = useState(c?.manager || '');
  const [risk, setRisk] = useState<Level>(c?.risk || 'low');
  const [impact, setImpact] = useState<Level>(c?.impact || 'low');
  const [backout, setBackout] = useState(c?.backout_plan || '');
  const [start, setStart] = useState(toLocalInput(c?.planned_start || null));
  const [end, setEnd] = useState(toLocalInput(c?.planned_end || null));
  const [cis, setCIs] = useState<Picked[]>(
    c ? c.cis.map((x) => ({ ci_id: x.ci_id, outage: x.outage, via: x.via || undefined })) : UUID_RE.test(preset) ? [{ ci_id: preset.toLowerCase(), outage: 'none' }] : [],
  );
  const [busy, setBusy] = useState(false);
  const pr = useProblems(KEYS);
  const set = <T,>(key: string, f: (x: T) => void) => (x: T) => { f(x); pr.clearKey(key); };
  const needsApproval = risk === 'high' || impact === 'high';

  const pageTitle = c ? 'Edit ' + c.ref : 'New change request';
  useTitle(pageTitle);

  // Other changes on these CIs in an overlapping window, as you plan.
  const [conflicts, setConflicts] = useState<Conflict[]>([]);
  const startISO = fromLocalInput(start);
  const endISO = fromLocalInput(end);
  const ciKey = cis.map((x) => x.ci_id).join(',');
  useEffect(() => {
    if (!ciKey || !startISO || !endISO || endISO <= startISO) {
      setConflicts([]);
      return;
    }
    let live = true;
    const q = new URLSearchParams({ ci: ciKey, start: startISO, end: endISO });
    if (c) q.set('exclude', c.id);
    host.api<Conflict[]>('/change-requests/conflicts?' + q).then((r) => { if (live) setConflicts(r || []); }, () => { if (live) setConflicts([]); });
    return () => { live = false; };
  }, [host, c, ciKey, startISO, endISO]);

  const save = async (submit: boolean) => {
    pr.clear();
    const local: string[] = [];
    if (!title.trim()) local.push('title: say what is being changed, in a line');
    if (start && !startISO) local.push('planned_start: not a time');
    if (end && !endISO) local.push('planned_end: not a time');
    if (startISO && endISO && endISO <= startISO) local.push('planned_end: must be after the start');
    if (local.length) {
      pr.show('Fix these before saving:', local);
      return;
    }
    const body = {
      title: title.trim(), description: description.trim(), requester: requester.trim(), implementer: implementer.trim(),
      manager: manager.trim(), risk, impact, backout_plan: backout.trim(), planned_start: startISO, planned_end: endISO,
      cis, source: UI_SOURCE,
    };
    setBusy(true);
    let saved: ChangeRequest;
    try {
      saved = c
        ? await host.api<ChangeRequest>('/change-requests/' + c.id, { method: 'PATCH', body })
        : await host.api<ChangeRequest>('/change-requests', { method: 'POST', body });
    } catch (e) {
      setBusy(false);
      pr.show(c ? 'Not saved:' : 'Not raised:', problemsOfError(e));
      return;
    }
    let flash = (c ? 'Saved ' : 'Raised ') + saved.ref + '.';
    if (submit) {
      try {
        saved = await host.api<ChangeRequest>('/change-requests/' + saved.id + '/transition', { method: 'POST', body: { to: 'submitted', source: UI_SOURCE } });
        flash = saved.status === 'approved' ? 'Submitted ' + saved.ref + ': pre-approved, as risk and impact are below high.'
          : 'Submitted ' + saved.ref + ' for approval by ' + (saved.manager || 'the manager') + '.';
      } catch (e) {
        if (!c) {
          // Saved as a draft: carry on editing it, with what blocks submitting.
          host.go('#/change-requests/' + saved.id + '/edit', 'Saved ' + saved.ref + ' as a draft; not submitted: ' + problemsOfError(e).join(' '));
          return;
        }
        setBusy(false);
        pr.show('Saved, but not submitted:', problemsOfError(e));
        return;
      }
    }
    host.go('#/change-requests?' + new URLSearchParams({ view: 'all', sel: saved.id }), flash);
  };
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    save(false);
  };

  const canSubmit = !c || c.status === 'draft';
  const back = c ? '#/change-requests?view=all&sel=' + c.id : '#/change-requests';
  return (
    <div className="r-page r-cr-form">
      <Crumbs trail={[
        ['Change requests', '#/change-requests'],
        ...(c ? [[c.ref, back], ['Edit', null]] as [string, string | null][] : [['New', null]] as [string, string | null][]),
      ]} />
      <Head title={pageTitle} sub={c ? c.title + ' (' + statusLabel(c.status).toLowerCase() + ')' : 'Work planned on production, and why'} />
      <form className="r-form" noValidate onSubmit={submit}>
        {pr.summaryBox}
        {c && (c.status === 'approved' || c.status === 'in_progress') ? (
          <p className="help">{c.ref} is {statusLabel(c.status).toLowerCase()}. It stays so after an edit; the history shows what changed.</p>
        ) : null}
        <Card title="What and why">
          <div className="form-grid">
            <TextField id="cr-title" label="Title" value={title} onChange={set('title', setTitle)} error={pr.err('title')}
              placeholder="Monthly OS updates on the database hosts" />
            <TextArea id="cr-description" label="What and why" value={description} onChange={set('description', setDescription)}
              error={pr.err('description')} help="What will be done, and the reason for it." />
            <TextArea id="cr-backout" label="Backout plan" value={backout} onChange={set('backout_plan', setBackout)}
              error={pr.err('backout_plan')} help="How to undo it if it goes wrong." rows={3} />
          </div>
        </Card>
        <Card title="When, who and how risky">
          <div className="form-grid">
            <div className="field form-field">
              <label htmlFor="cr-start">Planned start</label>
              <input id="cr-start" type="datetime-local" value={start} onChange={(e) => { setStart(e.target.value); pr.clearKey('planned_start'); }} />
              {pr.err('planned_start') ? <div className="field-error">{pr.err('planned_start')}</div> : null}
            </div>
            <div className="field form-field">
              <label htmlFor="cr-end">Planned end</label>
              <input id="cr-end" type="datetime-local" value={end} onChange={(e) => { setEnd(e.target.value); pr.clearKey('planned_end'); }} />
              {pr.err('planned_end') ? <div className="field-error">{pr.err('planned_end')}</div> : null}
            </div>
            <Select id="cr-risk" label="Risk" value={risk} options={LEVELS} onChange={(v: Level) => { setRisk(v); pr.clearKey('risk'); }} error={pr.err('risk')}
              help="How likely it is to go wrong." />
            <Select id="cr-impact" label="Impact" value={impact} options={LEVELS} onChange={(v: Level) => { setImpact(v); pr.clearKey('impact'); }} error={pr.err('impact')}
              help="How bad it would be if it did." />
            <TextField id="cr-requester" label="Requester" value={requester} onChange={set('requester', setRequester)} error={pr.err('requester')}
              help={c ? undefined : 'Leave empty for yourself.'} />
            <TextField id="cr-implementer" label="Implementer" value={implementer} onChange={set('implementer', setImplementer)}
              error={pr.err('implementer')} help="Who does the work." />
            <TextField id="cr-manager" label="Manager's email" value={manager} onChange={set('manager', setManager)} error={pr.err('manager')}
              placeholder="manager@example.com"
              help={needsApproval ? 'Needed: a high risk or high impact change waits for the manager to approve it.'
                : 'Only needed for high risk or high impact: anything lower is pre-approved when submitted.'} />
          </div>
        </Card>
        <Card title="CIs it touches">
          <CRCIPicker host={host} value={cis} onChange={(v) => { setCIs(v); pr.clearKey('cis'); }} error={pr.err('cis')} />
          {conflicts.length ? (
            <div className="r-cr-conflicts" role="note">
              <strong>Overlaps {conflicts.length === 1 ? 'another change' : conflicts.length + ' other changes'} on these CIs</strong>
              <ul>
                {conflicts.map((x) => (
                  <li key={x.id}>
                    <a href={'#/change-requests?view=all&sel=' + x.id}>{x.ref} {x.title}</a>{' '}
                    <span className="r-sub">{statusLabel(x.status)}, {windowText(x.planned_start, x.planned_end)}</span>
                  </li>
                ))}
              </ul>
            </div>
          ) : null}
          <ImpactCheck host={host} value={cis} onAdd={(add) => setCIs([...cis, ...add])} />
        </Card>
        <div className="form-actions">
          {canSubmit ? (
            <>
              <button type="button" className="btn btn-primary" disabled={busy} onClick={() => save(true)}>
                {busy ? 'Saving…' : needsApproval ? 'Save and submit for approval' : 'Save and submit'}
              </button>
              <button type="submit" className="btn" disabled={busy}>{c ? 'Save draft' : 'Save as draft'}</button>
            </>
          ) : (
            <button type="submit" className="btn btn-primary" disabled={busy}>{busy ? 'Saving…' : 'Save changes'}</button>
          )}
          <a className="btn" href={back}>Cancel</a>
        </div>
      </form>
    </div>
  );
}

// CRCIPicker lists the CIs a change touches, each with the outage it
// expects (parts of a component under it, "part of …"), and finds more
// with the shared CIFinder, a whole component with its parts included.
export function CRCIPicker({ host, value, onChange, error }: {
  host: Host;
  value: Picked[];
  onChange(v: Picked[]): void;
  error?: string;
}) {
  const [all, setAll] = useState<CI[] | null>(null);
  const [types, setTypes] = useState<CIType[]>([]);
  useEffect(() => {
    let live = true;
    host.cis<CI>().then((r) => { if (live) setAll(r.cis); }, () => {});
    host.api<CIType[]>('/types').then((r) => { if (live) setTypes(r || []); }, () => {});
    return () => { live = false; };
  }, [host]);
  const byID = new Map((all || []).map((c) => [c.id, c]));
  const label = (t: string) => typeLabel(types.find((x) => x.name === t), t);
  const nameOf = (id: string) => byID.get(id)?.name || id;
  const chosen = new Set(value.map((x) => x.ci_id));
  // Components first, each followed by its parts; then the rest, as picked.
  const order: Picked[] = [];
  for (const x of value) {
    if (x.via && chosen.has(x.via)) continue;
    order.push(x);
    order.push(...value.filter((y) => y.via === x.ci_id));
  }
  const partsOf = (id: string) => value.filter((y) => y.via === id).length;
  const setOutage = (ids: Set<string>, outage: Outage) => onChange(value.map((y) => (ids.has(y.ci_id) ? { ...y, outage } : y)));
  return (
    <div className="ke-picker">
      {value.length ? (
        <>
          {value.length > 1 ? (
            <div className="cr-set-all">
              <label htmlFor="cr-outage-all">Set every outage to</label>{' '}
              <select id="cr-outage-all" value="" onChange={(e) => e.target.value && setOutage(chosen, e.target.value as Outage)}>
                <option value="">…</option>
                {OUTAGES.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
              </select>
            </div>
          ) : null}
          <ul className="ke-chosen cr-chosen" aria-label="CIs it touches">
            {order.map((x) => {
              const c = byID.get(x.ci_id);
              const name = c?.name || x.ci_id;
              const n = partsOf(x.ci_id);
              const isPart = !!(x.via && chosen.has(x.via));
              return (
                <li key={x.ci_id} className={isPart ? 'cr-part' : undefined}>
                  <span>
                    {c ? <a href={'#/cis/' + x.ci_id}>{c.name}</a> : <span className="mono">{x.ci_id}</span>}
                    {c ? <span className="r-sub"> {label(c.type)}{c.status !== 'active' ? ', ' + c.status : ''}</span> : null}
                    {isPart ? <span className="r-sub">, part of {nameOf(x.via!)}</span> : null}
                    {n ? <span className="r-sub">, {n} {n === 1 ? 'part' : 'parts'}</span> : null}
                  </span>
                  {n ? (
                    <select aria-label={'Expected outage of ' + name + ' and its parts'} value=""
                      onChange={(e) => e.target.value && setOutage(new Set([x.ci_id, ...value.filter((y) => y.via === x.ci_id).map((y) => y.ci_id)]), e.target.value as Outage)}>
                      <option value="">Set all…</option>
                      {OUTAGES.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
                    </select>
                  ) : null}
                  <select aria-label={'Expected outage of ' + name} value={x.outage}
                    onChange={(e) => setOutage(new Set([x.ci_id]), e.target.value as Outage)}>
                    {OUTAGES.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
                  </select>
                  <button type="button" className="link-btn" aria-label={'Remove ' + name + (n ? ' and its parts' : '')}
                    onClick={() => onChange(value.filter((y) => y.ci_id !== x.ci_id && y.via !== x.ci_id))}>
                    {n ? 'Remove with parts' : 'Remove'}
                  </button>
                </li>
              );
            })}
          </ul>
        </>
      ) : <p className="r-empty">No CIs yet. Submitting needs at least one.</p>}
      <CIFinder host={host} idPrefix="cr-ci" chosen={chosen} error={error}
        onAdd={(items) => onChange([...value, ...items.filter((f) => !chosen.has(f.id)).map((f): Picked => ({ ci_id: f.id, outage: 'none', via: f.via }))])} />
    </div>
  );
}

// ImpactCheck asks ngcdb what a failure of the chosen CIs would reach and
// lists what is not chosen yet, to add (full impact as an outage,
// degraded as degraded).
function ImpactCheck({ host, value, onAdd }: { host: Host; value: Picked[]; onAdd(add: Picked[]): void }) {
  const [answer, setAnswer] = useState<{ key: string; res: ImpactResponse } | null>(null);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const key = value.map((x) => x.ci_id).join(',');
  const check = async () => {
    setBusy(true);
    setError('');
    try {
      setAnswer({ key, res: await host.api<ImpactResponse>('/impact?ci=' + encodeURIComponent(key)) });
    } catch (e) {
      setError((e as Error).message || String(e));
    } finally {
      setBusy(false);
    }
  };
  if (!value.length) return null;
  const chosen = new Set(value.map((x) => x.ci_id));
  const rest = answer ? answer.res.impacted.filter((a) => !chosen.has(a.ci.id)) : [];
  const toPicked = (a: ImpactResponse['impacted'][number]): Picked => ({ ci_id: a.ci.id, outage: a.impact === 'full' ? 'outage' : 'degraded' });
  return (
    <section className="r-cr-impact" aria-label="Impact">
      <div className="r-cr-impact-head">
        <button type="button" className="btn btn-small" disabled={busy} onClick={check}>
          {busy ? 'Checking…' : answer ? 'Check again' : 'Check what else they reach'}
        </button>
        {answer && answer.key !== key ? <span className="help">The CIs changed since; check again.</span> : null}
      </div>
      {error ? <div className="field-error" role="alert">{error}</div> : null}
      {answer ? (rest.length ? (
        <>
          <p className="help">If these CIs went down, ngcdb says these would be affected too. Add the ones this change touches.</p>
          <ul className="ke-chosen cr-reach">
            {rest.map((a) => (
              <li key={a.ci.id}>
                <span>
                  <a href={'#/cis/' + a.ci.id}>{a.ci.name}</a> <span className="r-sub">{a.ci.type}, {a.impact === 'full' ? 'down' : 'degraded'}</span>
                </span>
                <button type="button" className="link-btn" aria-label={'Add ' + a.ci.name} onClick={() => onAdd([toPicked(a)])}>Add</button>
              </li>
            ))}
          </ul>
          {rest.length > 1 ? <button type="button" className="link-btn" onClick={() => onAdd(rest.map(toPicked))}>Add all {rest.length}</button> : null}
        </>
      ) : <p className="help">Nothing else is affected.</p>) : null}
    </section>
  );
}
