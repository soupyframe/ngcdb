// SPDX-License-Identifier: AGPL-3.0-only

// The policy editor: #/compliance/new (?from=NAME copies a policy,
// ?restore=NAME brings back a deleted one, ?type=T preselects a type) and
// #/compliance/<name>/edit. It answers "what will this policy check, and
// what would it find?": which CIs it covers (a type, statuses and
// conditions) and what each must have, built from rows the type's schema
// and relationship types offer, with the server evaluating the unsaved
// policy as you edit (POST /api/compliance/preview). ngcdb is the source
// of truth for policies, so a save applies at once; the YAML is there to
// copy one elsewhere. A policy covers one or more types (or every type);
// a requirement with "or…" is a group of which one must hold
// (require_any), and a package row suggests the names the covered CIs have.
import { useEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react';
import type { Host } from '../host';
import { Time, actorText } from '../format';
import { typeLabel, type CIType, type RelType } from '../schema';
import { Card, Crumbs, ErrorBox, Head } from '../ui/parts';
import { problemsOfError } from '../ciform/fields';
import { propsOf } from '../schema';
import {
  DEFAULT_SEVERITY, POLICY_NAME_RE, POLICY_STATUSES, SEVERITIES, coveredTypes, filterText, parseFilter, policySubjects, policyYAML,
  requireBody, routeProblems, rowWords, typesBody,
  type DeletedPolicy, type PackageName, type Policy, type Preview, type Requirement, type Row,
} from './model';
import { ConditionList, RequirementList, type Packages } from './Conditions';
import { CILink, FailedList, PolicyHistory, RequireWords, UI_SOURCE, deletePolicy, policyHref } from './parts';

const PREVIEW_DELAY = 450; // ms after the last edit
const PREVIEW_LISTED = 25;

interface Loaded {
  types: CIType[];
  relTypes: RelType[];
  policy: Policy | null; // the one edited or copied
  restoring: DeletedPolicy | null;
}

export function PolicyEditorPage({ host }: { host: Host }) {
  const name = host.id;
  const restoreName = name ? '' : host.query.get('restore') || '';
  const from = name || (restoreName ? '' : host.query.get('from') || '');
  const [data, setData] = useState<Loaded | null>(null);
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    let live = true;
    Promise.all([
      host.api<CIType[]>('/types'),
      host.api<RelType[]>('/relationship-types').catch(() => [] as RelType[]),
      from ? host.api<Policy>('/policies/' + encodeURIComponent(from)) : Promise.resolve(null),
      restoreName ? host.api<DeletedPolicy[]>('/policies?deleted=true') : Promise.resolve([] as DeletedPolicy[]),
    ]).then(([types, relTypes, policy, deleted]) => {
      types.sort((a, b) => a.name.localeCompare(b.name));
      const restoring = restoreName ? (deleted || []).find((d) => d.definition.name === restoreName) || null : null;
      if (live) setData({ types, relTypes, policy, restoring });
    }, (e) => { if (live) setError(e); });
    return () => { live = false; };
  }, [host, from, restoreName]);

  useEffect(() => {
    if (data || error) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
  }, [data, error]);

  if (error) {
    return (
      <div className="r-page">
        <Crumbs trail={[['Compliance', '#/compliance'], [name || from || 'New policy', null]]} />
        <ErrorBox error={error} />
      </div>
    );
  }
  if (!data) return <p className="loading" role="status">Loading the policy…</p>;
  if (restoreName && !data.restoring) {
    return (
      <div className="r-page">
        <Crumbs trail={[['Compliance', '#/compliance'], ['Restore', null]]} />
        <Head title="Nothing to restore" />
        <p>
          No deleted policy called <code>{restoreName}</code> is waiting to be restored: it may exist again
          already. <a href={policyHref(restoreName)}>Look for it</a>.
        </p>
      </div>
    );
  }
  return <PolicyForm host={host} data={data} editing={!!name} />;
}

interface Problems {
  rows: Map<number, string>;
  lists: Map<string, string>;
  fields: Map<string, string>;
}
const NO_PROBLEMS: Problems = { rows: new Map(), lists: new Map(), fields: new Map() };

type PreviewState =
  | { state: 'empty' }
  | { state: 'ok'; data: Preview }
  | { state: 'refused'; general: string[]; placed: number }
  | { state: 'error'; error: unknown };

function PolicyForm({ host, data, editing }: { host: Host; data: Loaded; editing: boolean }) {
  const { types, relTypes, restoring } = data;
  const p = restoring ? restoring.definition : data.policy;
  const init = useMemo(() => (p
    ? {
      ...p, name: editing || restoring ? p.name : '', types: coveredTypes(p), selector: p.selector || [], require: p.require || [],
      require_any: p.require_any || [], statuses: p.statuses || [],
    }
    : {
      name: '', description: '', types: (host.query.get('type') || '').split(',').filter(Boolean), statuses: [] as string[],
      selector: [] as string[], require: [] as string[], require_any: [] as string[][],
    }), []); // eslint-disable-line react-hooks/exhaustive-deps
  const title = editing ? 'Edit ' + init.name : restoring ? 'Restore ' + init.name : 'New policy';
  useEffect(() => { document.title = title + ' · ngcdb'; }, [title]);

  const seq = useRef(0);
  const newRow = (): Row => ({ id: ++seq.current, kind: '', rel: false, pkg: false, seen: false, key: '', op: '', value: '' });
  const rowsOf = (filters: string[]): Row[] => filters.map((f) => {
    const parsed = parseFilter(f);
    return parsed ? { id: ++seq.current, ...parsed } : { ...newRow(), raw: f };
  });

  const [name, setName] = useState(init.name);
  const [description, setDescription] = useState(init.description || '');
  const [severity, setSeverity] = useState(init.severity || DEFAULT_SEVERITY);
  const [covered, setCovered] = useState<string[]>(init.types);
  const [statuses, setStatuses] = useState<string[]>(() => (init.statuses.length ? init.statuses : ['active']));
  const [selector, setSelector] = useState<Row[]>(() => rowsOf(init.selector));
  const [reqs, setReqs] = useState<Requirement[]>(() => {
    const groups = [...init.require.map((f) => [f]), ...init.require_any];
    const list = groups.map((g) => { const rows = rowsOf(g); return { id: rows[0].id, rows }; });
    if (list.length) return list;
    const r = newRow();
    return [{ id: r.id, rows: [r] }];
  });
  const require = useMemo(() => reqs.flatMap((q) => q.rows), [reqs]);
  const [problems, setProblems] = useState<Problems>(NO_PROBLEMS);
  const [summary, setSummary] = useState<{ title: string; items: string[] } | null>(null);
  const [busy, setBusy] = useState(false);
  const [preview, setPreview] = useState<PreviewState>({ state: 'empty' });
  const [previewBusy, setPreviewBusy] = useState(false);
  const [actionError, setActionError] = useState<unknown>(null);
  const [copied, setCopied] = useState('copy');
  const errRef = useRef<HTMLDivElement>(null);

  const subjects = useMemo(() => policySubjects(types, relTypes, covered), [types, relTypes, covered]);
  const typeByName = useMemo(() => new Map(types.map((t) => [t.name, t])), [types]);
  const coveredKey = [...covered].sort().join(',');
  const packages = useMemo<Packages>(() => {
    const cache = new Map<string, Promise<PackageName[]>>();
    return {
      scope: covered.length ? [...covered].sort().join(' or ') : '',
      lookup: (q: string) => {
        const k = q.toLowerCase();
        if (!cache.has(k)) {
          const params = new URLSearchParams({ q, limit: '20' });
          if (coveredKey) params.set('type', coveredKey);
          cache.set(k, host.api<PackageName[]>('/package-names?' + params).catch((e) => { cache.delete(k); throw e; }));
        }
        return cache.get(k)!;
      },
    };
  }, [host, coveredKey]); // eslint-disable-line react-hooks/exhaustive-deps

  // Keep "no statuses" (the default, active) as it was, so a policy from
  // Git saved here unchanged stays unchanged in `ngcdbctl policy diff`.
  const statusesOut = statuses.length === 1 && statuses[0] === 'active' && !init.statuses.length ? [] : statuses;
  const body = {
    name: name.trim(),
    description: description.trim(),
    severity,
    ...typesBody(covered),
    statuses: statusesOut,
    selector: selector.map(filterText).filter(Boolean),
    ...requireBody(reqs),
  };
  const yaml = policyYAML(body);

  // Live preview: the server evaluates the unsaved policy, a moment after
  // the last edit (at once when the page opens).
  const question = JSON.stringify({
    type: body.type, types: body.types, statuses: body.statuses, selector: body.selector, require: body.require, require_any: body.require_any,
  });
  const previewSeq = useRef(0);
  const firstPreview = useRef(true);
  useEffect(() => {
    const q = JSON.parse(question) as { require: string[]; require_any?: string[][] };
    const run = async () => {
      const n = ++previewSeq.current;
      if (!q.require.length && !(q.require_any || []).length) {
        setPreview({ state: 'empty' });
        setProblems((pr) => ({ ...pr, rows: new Map(), lists: new Map() }));
        return;
      }
      setPreviewBusy(true);
      try {
        const res = await host.api<Preview>('/compliance/preview', { method: 'POST', body: JSON.parse(question) });
        if (n !== previewSeq.current) return;
        setPreview({ state: 'ok', data: res });
        setProblems((pr) => ({ ...pr, rows: new Map(), lists: new Map() }));
      } catch (e) {
        if (n !== previewSeq.current) return;
        if ((e as { status?: number }).status === 422) {
          const routed = routeProblems(problemsOfError(e), { selector, require }, []);
          setProblems((pr) => ({ ...pr, rows: routed.rows, lists: routed.lists }));
          setPreview({ state: 'refused', general: routed.general, placed: routed.rows.size + routed.lists.size });
        } else {
          setPreview({ state: 'error', error: e });
        }
      } finally {
        if (n === previewSeq.current) setPreviewBusy(false);
      }
    };
    if (firstPreview.current) {
      firstPreview.current = false;
      run();
      return;
    }
    const t = setTimeout(run, PREVIEW_DELAY);
    return () => clearTimeout(t);
  }, [question]); // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => { if (summary) errRef.current?.focus(); }, [summary]);

  // Editing a row drops the server's complaint about it.
  // A row whose filter is unchanged (switched between text and guided) keeps it.
  const edited = (setter: (r: Row[]) => void, list: string, before: Row[]) => (rows: Row[], id?: number) => {
    setter(rows);
    dropProblem(list, before, rows, id);
  };
  const editedReqs = (next: Requirement[], id?: number) => {
    setReqs(next);
    dropProblem('require', require, next.flatMap((q) => q.rows), id);
  };
  const dropProblem = (list: string, before: Row[], rows: Row[], id?: number) => {
    const was = before.find((r) => r.id === id);
    const now = rows.find((r) => r.id === id);
    if (was && now && filterText(was) === filterText(now)) return;
    if (id !== undefined && (problems.rows.has(id) || problems.lists.has(list))) {
      setProblems((pr) => {
        const r = new Map(pr.rows);
        r.delete(id);
        const l = new Map(pr.lists);
        l.delete(list);
        return { ...pr, rows: r, lists: l };
      });
    }
  };
  const clearField = (k: string) => {
    if (problems.fields.has(k)) setProblems((pr) => { const f = new Map(pr.fields); f.delete(k); return { ...pr, fields: f }; });
  };

  const show = (title: string, list: string[]) => {
    const routed = routeProblems(list, { selector, require }, ['name', 'description', 'severity', 'type', 'types', 'statuses']);
    setProblems({ rows: routed.rows, lists: routed.lists, fields: routed.fields });
    setSummary({ title, items: list });
  };

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    setSummary(null);
    setProblems(NO_PROBLEMS);
    const local: string[] = [];
    if (!POLICY_NAME_RE.test(body.name)) local.push('name: use lower case letters, digits, ".", "_" and "-", starting with a letter or digit');
    if (!statuses.length) local.push('statuses: check at least one status');
    if (!body.require.length && !(body.require_any || []).length) local.push('require: add at least one requirement');
    if (local.length) { show('Fix these before saving:', local); return; }
    setBusy(true);
    try {
      if (!editing) {
        // PUT is an upsert: don't overwrite a policy that has this name.
        const exists = await host.api('/policies/' + encodeURIComponent(body.name)).then(() => true, (e) => {
          if ((e as { status?: number }).status === 404) return false;
          throw e;
        });
        if (exists) {
          setBusy(false);
          show('Not created:', ['name: a policy called ' + body.name + ' already exists; choose another name, or edit that one']);
          return;
        }
      }
      const res = await host.api<{ result?: string }>('/policies/' + encodeURIComponent(body.name), { method: 'PUT', body: { ...body, source: UI_SOURCE } });
      host.changed();
      host.go(policyHref(body.name), res?.result === 'unchanged' ? 'Nothing changed.'
        : (restoring ? 'Restored policy ' : res?.result === 'created' ? 'Created policy ' : 'Saved policy ') + body.name + '.');
    } catch (e) {
      setBusy(false);
      show(editing ? 'Not saved:' : 'Not created:', problemsOfError(e));
    }
  };

  const remove = async () => {
    setActionError(null);
    const e = await deletePolicy(host, init.name);
    if (e) setActionError(e);
  };

  const copy = () => {
    navigator.clipboard.writeText(yaml).then(
      () => { setCopied('copied'); setTimeout(() => setCopied('copy'), 1500); },
      () => setCopied('copy failed'),
    );
  };

  const words = (rows: Row[]) => rows.map((r) => rowWords(r, subjects)).filter(Boolean);
  const join = (ws: string[]): ReactNode => ws.map((w, i) => <span key={i}>{i ? (i === ws.length - 1 ? ' and ' : ', ') : ''}<code>{w}</code></span>);
  const selWords = words(selector);
  const reqWords = reqs.map((q) => q.rows.map((r) => ({ words: rowWords(r, subjects), filter: filterText(r) })).filter((w) => w.words))
    .filter((g) => g.length);
  const typeName = (t: string) => {
    const ct = typeByName.get(t);
    return ct ? (typeLabel(ct) === t ? t : typeLabel(ct) + ' (' + t + ')') : t + ' (no such type)';
  };
  const coveredText = covered.length ? [...covered].sort().join(' and ') : '';
  const shownStatuses = body.statuses.length ? body.statuses : ['active'];

  const fieldError = (k: string) => {
    const m = problems.fields.get(k);
    return m ? <div id={'pol-' + k + '-err'} className="field-error">{m}</div> : null;
  };

  return (
    <div className="r-page r-policy">
      <Crumbs trail={[
        ['Compliance', '#/compliance'],
        ...(editing ? [[init.name, policyHref(init.name)], ['Edit', null]] as [string, string | null][]
          : [[restoring ? 'Restore' : 'New policy', null]] as [string, string | null][]),
      ]} />
      <Head
        title={title}
        sub={editing ? 'Saved changes apply at once and are kept in its history.' : restoring ? 'Deleted policy' : 'Compliance policy'}
        danger={editing ? <button type="button" className="btn btn-danger" onClick={remove}>Delete policy</button> : undefined}
      />
      {actionError ? <ErrorBox error={actionError} /> : null}
      <form className="r-form pol-form" noValidate onSubmit={submit}>
        {restoring ? (
          <p className="r-notice">
            This is <code>{restoring.definition.name}</code> as it was when {actorText(restoring.actor)} deleted
            it <Time iso={restoring.deleted_at} rel />. Check the preview (CI types may have changed since), then restore it;
            its history carries on.
          </p>
        ) : null}
        {summary ? (
          <div className="error-box" role="alert" tabIndex={-1} ref={errRef}>
            <strong>{summary.title}</strong>
            <ul>{summary.items.map((x, i) => <li key={i}>{x}</li>)}</ul>
          </div>
        ) : null}
        <div className="pol-layout">
          <div className="pol-main">
            <Step n="1" title="Name it">
              <div className="form-grid">
                <div className="field form-field">
                  <label htmlFor="pol-name">Name</label>
                  <input id="pol-name" type="text" required autoComplete="off" spellCheck={false} readOnly={editing}
                    placeholder="backup-daily" value={name} aria-invalid={problems.fields.has('name') || undefined}
                    onChange={(e) => { setName(e.target.value); clearField('name'); }} />
                  <div className="help">{editing ? 'To rename, duplicate it and delete this one.' : 'Lower case letters, digits, ".", "_" and "-".'}</div>
                  {fieldError('name')}
                </div>
                <div className="field form-field">
                  <label htmlFor="pol-desc">Description</label>
                  <input id="pol-desc" type="text" autoComplete="off" placeholder="What the policy expects, in one sentence"
                    value={description} onChange={(e) => { setDescription(e.target.value); clearField('description'); }} />
                  {fieldError('description')}
                </div>
                <div className="field form-field">
                  <label htmlFor="pol-sev">Severity</label>
                  <select id="pol-sev" value={severity} onChange={(e) => { setSeverity(e.target.value); clearField('severity'); }}>
                    {SEVERITIES.map((s) => <option key={s} value={s}>{s}</option>)}
                  </select>
                  <div className="help">How much a failure matters: no antivirus is critical, a wrong vCPU count low.</div>
                  {fieldError('severity')}
                </div>
              </div>
            </Step>
            <Step n="2" title="Which CIs does it check?" help="All conditions must match. Retired CIs are never checked.">
              <div className="form-grid">
                <div className="field form-field">
                  <label htmlFor="pol-type">CI types</label>
                  <div className="pol-types">
                    {covered.length ? (
                      <ul className="pol-type-chips" aria-label="Types checked">
                        {covered.map((t) => (
                          <li key={t} className="chip">
                            {typeName(t)}
                            <button type="button" className="chip-x" aria-label={'Stop checking ' + t} title="Remove"
                              onClick={() => { setCovered(covered.filter((x) => x !== t)); clearField('type'); clearField('types'); }}>×</button>
                          </li>
                        ))}
                      </ul>
                    ) : <span className="pol-types-any">Any type</span>}
                    <select id="pol-type" value="" aria-describedby="pol-type-help" onChange={(e) => {
                      if (e.target.value) setCovered([...covered, e.target.value]);
                      clearField('type'); clearField('types');
                    }}>
                      <option value="">{covered.length ? '+ another type…' : '+ only a type…'}</option>
                      {types.filter((t) => !covered.includes(t.name)).map((t) => <option key={t.name} value={t.name}>{typeName(t.name)}</option>)}
                    </select>
                  </div>
                  <div className="help" id="pol-type-help">One or more, such as Virtual machine and Server; none checks every type.</div>
                  {fieldError('type')}
                  {fieldError('types')}
                </div>
                <div className="field form-field">
                  <span className="label">Statuses</span>
                  <fieldset className="checks">
                    <legend className="visually-hidden">Statuses</legend>
                    {POLICY_STATUSES.map((st) => (
                      <label key={st} htmlFor={'pol-st-' + st}>
                        <input type="checkbox" id={'pol-st-' + st} value={st} checked={statuses.includes(st)} onChange={(e) => {
                          const on = e.target.checked;
                          setStatuses((cur) => POLICY_STATUSES.filter((x) => (x === st ? on : cur.includes(x))));
                          clearField('statuses');
                        }} /> {st}
                      </label>
                    ))}
                  </fieldset>
                  {fieldError('statuses')}
                </div>
              </div>
              <h3>Only CIs where…</h3>
              <ConditionList
                id="pol-sel"
                rows={selector}
                onChange={edited(setSelector, 'selector', selector)}
                subjects={subjects}
                packages={packages}
                addLabel="Add a condition"
                empty="No conditions: every CI of the type and statuses above."
                rowErrors={problems.rows}
                listError={problems.lists.get('selector')}
                newRow={newRow}
              />
            </Step>
            <Step n="3" title="What must each one have?"
              help="Every requirement must hold; use “or…” when either of two will do (a Linux or a Windows package). A CI that lacks the value fails. Best value is observed if there is one, else intended.">
              <RequirementList
                id="pol-req"
                reqs={reqs}
                onChange={editedReqs}
                subjects={subjects}
                empty="Add at least one requirement: what every covered CI must satisfy."
                rowErrors={problems.rows}
                listError={problems.lists.get('require')}
                newRow={newRow}
                packages={packages}
              />
            </Step>
          </div>
          <aside className="pol-side">
            <Card title="Preview">
              <p className="pol-summary">
                Checks <strong>{shownStatuses.join(' or ')}</strong> <strong>{coveredText || 'CIs of any type'}</strong>{coveredText ? ' CIs' : ''}
                {selWords.length ? <> where {join(selWords)}</> : null}.{' '}
                {reqWords.length ? <>Each passes only if <RequireWords items={reqWords} />.</> : <span className="muted">No requirement yet.</span>}
              </p>
              <div className={'pol-preview-body' + (previewBusy ? ' is-loading' : '')} aria-live="polite">
                <PreviewBody preview={preview} typeProps={(t) => propsOf(typeByName.get(t))} />
              </div>
            </Card>
            <details className="r-card pol-yaml">
              <summary>As YAML <button type="button" className="btn btn-small btn-copy" onClick={(e) => { e.preventDefault(); copy(); }}>{copied}</button></summary>
              <p className="help">What <code>ngcdbctl policy apply</code> reads.</p>
              <pre className="json" id="pol-yaml">{yaml}</pre>
            </details>
            {editing ? <div className="r-card"><PolicyHistory host={host} name={init.name} /></div> : null}
          </aside>
        </div>
        <div className="form-actions">
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {busy ? 'Saving…' : editing ? 'Save changes' : restoring ? 'Restore policy' : 'Create policy'}
          </button>
          <a className="btn" href={editing ? policyHref(init.name) : '#/compliance'}>Cancel</a>
        </div>
      </form>
    </div>
  );
}

function Step({ n, title, help, children }: { n: string; title: string; help?: string; children: ReactNode }) {
  return (
    <section className="r-card pol-step" aria-labelledby={'pol-step-' + n}>
      <h2 id={'pol-step-' + n}><span className="pol-step-n" aria-hidden="true">{n}</span> {title}</h2>
      {help ? <p className="help">{help}</p> : null}
      {children}
    </section>
  );
}

function PreviewBody({ preview, typeProps }: { preview: PreviewState; typeProps(t: string): ReturnType<typeof propsOf> }) {
  switch (preview.state) {
    case 'empty':
      return <p className="muted">Add a requirement to see what the policy would find.</p>;
    case 'error':
      return <div className="warn-box"><strong>Could not preview:</strong> {(preview.error as Error)?.message || String(preview.error)}</div>;
    case 'refused':
      return (
        <div className="warn-box">
          <strong>The server would refuse this policy.</strong>
          {preview.general.length ? <ul>{preview.general.map((m, i) => <li key={i}>{m}</li>)}</ul> : null}
          {preview.placed ? <div>{preview.placed === 1 ? 'The problem is shown on its condition.' : 'The problems are shown on their conditions.'}</div> : null}
        </div>
      );
    case 'ok': {
      const r = preview.data.result;
      const failures = r.failures || [];
      return (
        <>
          <div className="pol-counts">
            <span className="pol-count"><b>{r.checked}</b> checked</span>
            <span className="pol-count ok"><b>{r.passed}</b> pass</span>
            <span className={'pol-count' + (r.failed ? ' bad' : '')}><b>{r.failed}</b> fail</span>
          </div>
          {!r.checked ? <p className="muted">No CI matches the type, statuses and conditions, so nothing would be checked.</p>
            : r.failed ? (
              <>
                <h3>Would fail</h3>
                <ul className="pv-list">
                  {failures.slice(0, PREVIEW_LISTED).map((x) => (
                    <li key={x.ci.id}>
                      <CILink ci={x.ci} newTab />
                      <FailedList failed={x.failed} props={typeProps(x.ci.type)} />
                    </li>
                  ))}
                </ul>
                {failures.length > PREVIEW_LISTED ? <p className="muted">{failures.length - PREVIEW_LISTED} more</p> : null}
              </>
            ) : <p className="r-quiet">✓ Every CI it checks would pass.</p>}
          <p className="help">Evaluated <Time iso={preview.data.evaluated_at} rel />. Nothing is saved until you save.</p>
        </>
      );
    }
  }
}
