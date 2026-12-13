// SPDX-License-Identifier: AGPL-3.0-only

// The compliance report (#/compliance?view=cis&failing=1&q=&sel=): which
// policies fail, and which CIs fail them? Every policy evaluated now, as a
// list of policies (or of the CIs that fail one) with a preview of the
// selected one: what it covers and requires, in words, and each failing
// CI with the requirements it fails and the value compared. Deleted
// policies are folded at the end, with Restore.
import { useEffect, useMemo, useState } from 'react';
import { Explorer, type Column } from '../Explorer';
import { KV, Segmented, Time, plural } from '../format';
import { replaceParams, type Host } from '../host';
import { propsOf, type CIType, type RelType, type Schema } from '../schema';
import { Card, Count, ErrorBox, Head, SeverityBadge, StatusBadge } from '../ui/parts';
import {
  bySeverity, coveredTypes, filterWords, policySubjects, severityRank,
  type ComplianceReport, type DeletedPolicy, type FailedRequirement, type Link, type Policy, type PolicyResult, type Subjects,
} from './model';
import { CILink, DeletedPolicies, FailedList, PolicyHistory, RequireWords, deletePolicy, policyHref } from './parts';

const LISTED = 100; // failing CIs listed in a policy's preview

interface Loaded {
  report: ComplianceReport;
  defs: Map<string, Policy>;
  types: CIType[];
  relTypes: RelType[];
  deleted: DeletedPolicy[];
}

interface FailingCI {
  ci: Link;
  fails: { policy: string; description?: string; severity?: string; failed: FailedRequirement[] }[];
}

function hashFor(view: string, failing: boolean, q: string): string {
  const p = new URLSearchParams();
  if (view === 'cis') p.set('view', 'cis');
  if (failing && view !== 'cis') p.set('failing', '1');
  if (q) p.set('q', q);
  const s = p.toString();
  return '#/compliance' + (s ? '?' + s : '');
}

// Result is a policy's outcome: failing is the state that matters; a pass
// or a policy that covers nothing stays grey (guide §6).
function Result({ r }: { r: PolicyResult }) {
  if (!r.checked) return <span className="r-sub">covers none</span>;
  if (r.failed) return <span className="r-tag r-tag-bad">{r.failed} failing</span>;
  return <span className="r-sub">✓ all pass</span>;
}

export function Compliance({ host }: { host: Host }) {
  const q = host.query;
  const view = q.get('view') === 'cis' ? 'cis' : 'policies';
  const failingOnly = q.get('failing') === '1';
  const [data, setData] = useState<Loaded | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [text, setText] = useState(() => q.get('q') || '');
  const [needle, setNeedle] = useState(text.trim().toLowerCase());
  const [actionError, setActionError] = useState<unknown>(null);

  useEffect(() => {
    let live = true;
    Promise.all([
      host.api<ComplianceReport>('/compliance'),
      host.api<Policy[]>('/policies'),
      host.api<CIType[]>('/types'),
      host.api<RelType[]>('/relationship-types').catch(() => [] as RelType[]),
      host.api<DeletedPolicy[]>('/policies?deleted=true').catch(() => [] as DeletedPolicy[]),
    ]).then(([report, policies, types, relTypes, deleted]) => {
      if (live) setData({ report, defs: new Map(policies.map((p) => [p.name, p])), types, relTypes, deleted: deleted || [] });
    }, (e) => { if (live) setError(e); });
    return () => { live = false; };
  }, [host]);

  useEffect(() => { document.title = 'Compliance · ngcdb'; }, []);
  useEffect(() => {
    if (data) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
  }, [data]);
  useEffect(() => {
    const t = setTimeout(() => {
      setNeedle(text.trim().toLowerCase());
      replaceParams({ q: text.trim() });
    }, 120);
    return () => clearTimeout(t);
  }, [text]);

  const typeByName = useMemo(() => new Map((data?.types || []).map((t) => [t.name, t])), [data]);
  const propsFor = useMemo(() => {
    const cache = new Map<string, Record<string, Schema>>();
    return (t: string) => {
      if (!cache.has(t)) cache.set(t, propsOf(typeByName.get(t)));
      return cache.get(t)!;
    };
  }, [typeByName]);
  const subjectsFor = useMemo(() => {
    const cache = new Map<string, Subjects>();
    return (t: string) => {
      if (!cache.has(t)) cache.set(t, policySubjects(data?.types || [], data?.relTypes || [], t.split(',')));
      return cache.get(t)!;
    };
  }, [data]);

  // Most severe first, then by name.
  const results = useMemo(() => [...(data?.report.policies || [])].sort(bySeverity), [data]);
  const policyRows = useMemo(() => (failingOnly ? results.filter((r) => r.failed) : results), [results, failingOnly]);
  const ciRows = useMemo(() => {
    const byCI = new Map<string, FailingCI>();
    for (const r of results) {
      for (const x of r.failures || []) {
        if (!byCI.has(x.ci.id)) byCI.set(x.ci.id, { ci: x.ci, fails: [] });
        byCI.get(x.ci.id)!.fails.push({ policy: r.policy, description: r.description, severity: r.severity, failed: x.failed });
      }
    }
    // The CIs failing the most severe policy first (fails are in severity
    // order already), then by name.
    const worst = (r: FailingCI) => severityRank(r.fails[0]?.severity);
    return [...byCI.values()].sort((a, b) => worst(a) - worst(b) ||
      a.ci.name.localeCompare(b.ci.name, undefined, { numeric: true }) || a.ci.type.localeCompare(b.ci.type));
  }, [results]);

  const shownPolicies = useMemo(() => (!needle ? policyRows : policyRows.filter((r) => [r.policy, r.description, ...coveredTypes(r), ...(r.failures || []).map((x) => x.ci.name)]
    .join('\n').toLowerCase().includes(needle))), [policyRows, needle]);
  const shownCIs = useMemo(() => (!needle ? ciRows : ciRows.filter((r) => [r.ci.name, r.ci.type, r.ci.status, ...r.fails.map((x) => x.policy)]
    .join('\n').toLowerCase().includes(needle))), [ciRows, needle]);

  if (error) return <ErrorBox error={error} />;
  if (!data) return <p className="loading" role="status">Evaluating policies…</p>;

  const failingCIs = ciRows.length;
  const sub = results.length
    ? <>{failingCIs ? <>{failingCIs} {plural(failingCIs, 'CI fails', 'CIs fail')} a policy</> : <>All {results.length} {plural(results.length, 'policy passes', 'policies pass')}</>} · evaluated <Time iso={data.report.evaluated_at} rel /></>
    : undefined;
  const head = <Head title="Compliance" sub={sub} primary={<a className="btn btn-primary" href="#/compliance/new">New policy</a>} />;

  if (!results.length) {
    return (
      <div className="r-page r-compliance">
        {head}
        <Card>
          <p className="r-empty">
            No policies yet. A policy says which CIs it covers and what each must have.{' '}
            <a href="#/compliance/new">Create one</a>, or load <code>examples/policies</code> with <code>ngcdbctl policy apply</code>.
          </p>
        </Card>
        <DeletedPolicies host={host} deleted={data.deleted} />
      </div>
    );
  }

  const remove = async (name: string) => {
    setActionError(null);
    const e = await deletePolicy(host, name);
    if (e) setActionError(e);
  };

  const policyColumns: Column<PolicyResult>[] = [
    { label: 'Policy', cell: (r) => <><span className="mono">{r.policy}</span>{r.description ? <div className="sub">{r.description}</div> : null}</> },
    { label: 'Severity', className: 'r-col-status', cell: (r) => <SeverityBadge severity={r.severity} /> },
    { label: 'Type', cell: (r) => {
      const ts = coveredTypes(r);
      return ts.length
        ? <>{ts.map((t, i) => <span key={t}>{i ? ', ' : ''}<a href={'#/cis?type=' + encodeURIComponent(t)}>{t}</a></span>)}</>
        : <span className="r-sub">any</span>;
    } },
    { label: 'Checked', num: true, cell: (r) => String(r.checked) },
    { label: 'Result', cell: (r) => <Result r={r} /> },
  ];
  const ciColumns: Column<FailingCI>[] = [
    { label: 'CI', cell: (r) => <a href={'#/cis/' + r.ci.id}>{r.ci.name}</a> },
    { label: 'Type', cell: (r) => r.ci.type },
    { label: 'Status', className: 'r-col-status', cell: (r) => <StatusBadge status={r.ci.status} /> },
    { label: 'Worst', className: 'r-col-status', cell: (r) => <SeverityBadge severity={r.fails[0]?.severity} /> },
    { label: 'Fails', cell: (r) => <ul className="chips">{r.fails.map((x) => <li key={x.policy}>{x.policy}</li>)}</ul> },
  ];

  const policyPreview = (r: PolicyResult) => {
    const d = data.defs.get(r.policy) || ({ name: r.policy } as Policy);
    const covered = coveredTypes(r);
    const subj = subjectsFor(covered.join(','));
    const words = (f: string) => ({ words: filterWords(f, subj), filter: f });
    const reqs = [...(d.require || []).map((f) => [words(f)]), ...(d.require_any || []).map((g) => g.map(words))];
    const failures = r.failures || [];
    const statuses = d.statuses && d.statuses.length ? d.statuses : ['active'];
    return (
      <div className="r-pv">
        <h2 className="r-pv-name"><span className="mono">{r.policy}</span></h2>
        <div className="r-pv-sub">{r.description || <span className="muted">No description.</span>}</div>
        <div className="r-pv-actions">
          <a className="btn btn-primary btn-small" href={'#/compliance/' + encodeURIComponent(r.policy) + '/edit'}>Edit</a>
          <a className="btn btn-small" href={'#/compliance/new?from=' + encodeURIComponent(r.policy)}>Duplicate</a>
          <button type="button" className="btn btn-danger btn-small r-push" onClick={() => remove(r.policy)}>Delete</button>
        </div>
        <KV pairs={[
          ['Severity', <SeverityBadge severity={r.severity} />],
          ['Checks', <>{statuses.join(' or ')} {covered.length ? covered.join(' and ') : 'CIs of any type'}{(d.selector || []).length ? <> where {wordList(d.selector!, subj)}</> : null}</>],
          ['Requires', reqs.length ? <RequireWords items={reqs} /> : undefined],
          ['Result', r.checked ? <>{r.checked} checked, {r.passed} pass, {r.failed} fail</> : 'No CI matches its type, statuses and conditions.'],
          ['Updated', d.updated_at ? <Time iso={d.updated_at} rel /> : undefined],
        ]} />
        {failures.length ? (
          <>
            <h3>Failing CIs <Count n={failures.length} /></h3>
            <ul className="pv-list">
              {failures.slice(0, LISTED).map((x) => (
                <li key={x.ci.id}>
                  <CILink ci={x.ci} />
                  <FailedList failed={x.failed} props={propsFor(x.ci.type)} />
                </li>
              ))}
            </ul>
            {failures.length > LISTED ? (
              <p className="r-quiet">{failures.length - LISTED} more in <a href="#/compliance?view=cis">the failing CIs view</a>.</p>
            ) : null}
          </>
        ) : null}
        <PolicyHistory key={r.policy} host={host} name={r.policy} />
      </div>
    );
  };

  const ciPreview = (r: FailingCI) => (
    <div className="r-pv">
      <h2 className="r-pv-name"><a href={'#/cis/' + r.ci.id}>{r.ci.name}</a></h2>
      <div className="r-pv-sub">{r.ci.type} · <StatusBadge status={r.ci.status} /> · fails {r.fails.length} {plural(r.fails.length, 'policy', 'policies')}</div>
      {r.fails.map((x) => (
        <div key={x.policy}>
          <h3><a className="mono" href={policyHref(x.policy)}>{x.policy}</a> <SeverityBadge severity={x.severity} /></h3>
          {x.description ? <p className="r-quiet">{x.description}</p> : null}
          <FailedList failed={x.failed} props={propsFor(r.ci.type)} />
        </div>
      ))}
    </div>
  );

  const total = view === 'cis' ? ciRows.length : policyRows.length;
  const shown = view === 'cis' ? shownCIs.length : shownPolicies.length;
  const noun = view === 'cis' ? ['failing CI', 'failing CIs'] : ['policy', 'policies'];
  const count = needle ? `${shown} of ${total} ${noun[1]} match` : `${total} ${plural(total, noun[0], noun[1])}`;

  return (
    <div className="r-page r-compliance">
      {head}
      {actionError ? <ErrorBox error={actionError} /> : null}
      <div className="filters" role="search">
        <Segmented
          legend="Show"
          name="f-comp-view"
          options={[['policies', 'policies'], ['cis', 'failing CIs']]}
          value={view}
          onChange={(v) => { location.hash = hashFor(v, failingOnly, text.trim()); }}
        />
        {view === 'policies' ? (
          <div className="field">
            <span className="label">Result</span>
            <label className="check" htmlFor="f-failing">
              <input type="checkbox" id="f-failing" checked={failingOnly}
                onChange={(e) => { location.hash = hashFor(view, e.target.checked, text.trim()); }} /> failing only
            </label>
          </div>
        ) : null}
        <div className="field grow">
          <label htmlFor="f-q">Filter</label>
          <input id="f-q" type="search" placeholder="Filter this list" autoComplete="off" value={text}
            aria-describedby="list-count" onChange={(e) => setText(e.target.value)} />
        </div>
      </div>
      <p className="muted" role="status" id="list-count">{count}</p>
      {view === 'cis' ? (
        <Explorer
          host={host}
          caption="Non-compliant CIs"
          rows={shownCIs}
          columns={ciColumns}
          rowKey={(r) => r.ci.id}
          href={(r) => '#/cis/' + r.ci.id}
          preview={ciPreview}
          selected={q.get('sel') || ''}
        />
      ) : (
        <Explorer
          host={host}
          caption="Compliance policies"
          rows={shownPolicies}
          columns={policyColumns}
          rowKey={(r) => r.policy}
          href={(r) => '#/compliance/' + encodeURIComponent(r.policy) + '/edit'}
          preview={policyPreview}
          selected={q.get('sel') || ''}
        />
      )}
      <DeletedPolicies host={host} deleted={data.deleted} />
    </div>
  );
}

// wordList is a policy's filters in plain words, each with the filter
// itself in a tooltip, joined "a, b and c".
function wordList(filters: string[], subj: Subjects) {
  return (
    <>
      {filters.map((f, i) => (
        <span key={i}>
          {i ? (i === filters.length - 1 ? ' and ' : ', ') : ''}
          <code title={f}>{filterWords(f, subj)}</code>
        </span>
      ))}
    </>
  );
}
