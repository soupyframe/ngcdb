// SPDX-License-Identifier: AGPL-3.0-only

// A CI's page (#/cis/<id>), in this order: the head, the
// type's facts, what needs attention (nothing when all is well), then tabs.
// Edit opens the form (web/src/ciform); adding a relationship is inline in
// the Relationships tab.
import { useCallback, useEffect, useMemo, useState, type ReactNode } from 'react';
import type { Host } from '../host';
import { pushParams } from '../host';
import { Time } from '../format';
import { factsOf, keyLabel, propsOf, typeLabel, type CIType, type RelType } from '../schema';
import { Value } from '../ui/Value';
import { Crumbs, ErrorBox, Facts, Head, NeedsAttention, SeverityBadge, StatusBadge, Tabs, type Attention } from '../ui/parts';
import { effective, lastObserved, tabOf, words, type CI, type CILink, type Compliance, type EdgeDrift, type Rel, type Tab } from './model';
import type { KnownError } from '../known/model';
import { outageLabel, statusLabel as crStatusLabel, windowText, type ChangeRequest } from '../cr/model';
import type { Proposals } from '../proposals/model';
import { Overview } from './Overview';
import { RelationshipsTab } from './RelationshipsTab';
import { ImpactTab, MoreTab } from './OtherTabs';
import { ChangesTab } from './ChangesTab';

export interface Loaded {
  ci: CI;
  type?: CIType;
  types: CIType[];
  relTypes: RelType[];
  rels: Rel[];
  names: Map<string, CILink>;
}

export function CIPage({ host }: { host: Host }) {
  const id = host.id;
  const [data, setData] = useState<Loaded | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [compliance, setCompliance] = useState<Compliance | null>(null);
  const [edgeDrift, setEdgeDrift] = useState<EdgeDrift | null>(null);
  const [knownErrors, setKnownErrors] = useState<KnownError[]>([]);
  const [changes, setChanges] = useState<ChangeRequest[]>([]);
  const [proposals, setProposals] = useState<Proposals | null>(null);
  const [tab, setTab] = useState<Tab>(tabOf(host.query.get('at')));
  const [copied, setCopied] = useState(false);

  const load = useCallback(() => {
    Promise.all([
      host.api<CI>('/cis/' + id),
      host.api<CIType[]>('/types'),
      host.api<RelType[]>('/relationship-types').catch(() => [] as RelType[]),
      host.api<Rel[]>('/cis/' + id + '/relationships'),
      host.api<CILink[]>('/cis?limit=5000').catch(() => [] as CILink[]),
    ]).then(([ci, types, relTypes, rels, cis]) => {
      const names = new Map(cis.map((c) => [c.id, { id: c.id, type: c.type, name: c.name, status: c.status }]));
      setData({ ci, type: types.find((t) => t.name === ci.type), types, relTypes, rels, names });
      document.title = ci.name + ' · ' + ci.type + ' · ngcdb';
    }).catch(setError);
    host.api<Compliance>('/cis/' + id + '/compliance').then(setCompliance).catch(() => setCompliance(null));
    host.api<EdgeDrift>('/cis/' + id + '/edge-drift').then(setEdgeDrift).catch(() => setEdgeDrift(null));
    host.api<KnownError[]>('/cis/' + id + '/known-errors').then((r) => setKnownErrors(r || [])).catch(() => setKnownErrors([]));
    host.api<ChangeRequest[]>('/cis/' + id + '/change-requests').then((r) => setChanges(r || [])).catch(() => setChanges([]));
    host.api<Proposals>('/proposals?ci=' + id).then(setProposals).catch(() => setProposals(null));
  }, [host, id]);
  useEffect(load, [load]);
  useEffect(() => { if (data) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus(); }, [data?.ci.id]);

  const relTypeByName = useMemo(() => new Map((data?.relTypes || []).map((r) => [r.name, r])), [data]);

  if (error) return <ErrorBox error={error} />;
  if (!data) return <p className="muted">Loading CI…</p>;
  const { ci, type } = data;
  const props = propsOf(type);
  const attrs = ci.attributes || {};

  // Facts: the type's x-ngcdb-facts (guide §2); a key with no value is left out.
  const factKeys = factsOf(type);
  const facts = factKeys.flatMap((k): { label: string; value: ReactNode }[] => {
    if (k === 'owner') return ci.owner ? [{ label: 'Owner', value: ci.owner }] : [];
    if (k === 'observed') {
      const at = lastObserved(ci);
      return at ? [{ label: 'Observed', value: <Time iso={at} rel /> }] : [];
    }
    if (k === 'placement') {
      const toOne = new Set(data.relTypes.filter((r) => /_to_one$/.test(r.cardinality || '')).map((r) => r.name));
      const byType = new Map<string, string[]>();
      for (const r of data.rels) {
        if (r.from_ci !== ci.id || r.kind !== 'observed' || !toOne.has(r.type)) continue;
        byType.set(r.type, [...(byType.get(r.type) || []), r.to_ci]);
      }
      return [...byType.entries()].map(([t, ids]) => ({
        label: words(t).replace(/^./, (c) => c.toUpperCase()),
        value: <>{[...new Set(ids)].map((oid, i) => <span key={oid}>{i ? ', ' : ''}<a href={'#/cis/' + oid}>{data.names.get(oid)?.name || 'unknown CI'}</a></span>)}</>,
      }));
    }
    const v = effective(attrs[k]);
    if (v === undefined || v === null || (Array.isArray(v) && !v.length)) return [];
    return [{ label: keyLabel(k, props[k]).replace(/^./, (c) => c.toUpperCase()), value: <Value v={v} p={props[k]} /> }];
  });

  const attention: Attention[] = [];
  const drift = ci.drift || [];
  if (drift.length) {
    attention.push({
      kind: 'drift',
      title: 'Drift',
      body: <>{drift.length === 1 ? '1 value differs' : drift.length + ' values differ'} from what is observed: {drift.map((d) => keyLabel(d.key, props[d.key])).join(', ')}</>,
    });
  }
  if (ci.status === 'stale') {
    attention.push({ kind: 'stale', title: 'Stale', body: <>collectors stopped reporting it (last change <Time iso={ci.updated_at} rel />)</> });
  }
  const failing = (compliance?.policies || []).filter((p) => !p.compliant);
  if (failing.length) {
    attention.push({
      kind: 'policy',
      title: failing.length === 1 ? 'Fails a policy' : 'Fails ' + failing.length + ' policies',
      // Most severe first (the API's order), each with its severity.
      body: <>{failing.map((p, i) => <span key={p.policy}>{i ? ', ' : ''}<a href={'#/compliance?sel=' + encodeURIComponent(p.policy)}>{p.policy}</a> <SeverityBadge severity={p.severity} /></span>)}</>,
    });
  }
  for (const k of knownErrors) {
    attention.push({
      kind: 'known',
      title: 'Known error',
      body: <><a href={'#/known-errors?sel=' + k.id}>{k.ref} {k.title}</a>{k.workaround ? <>: workaround: {k.workaround}</> : ' (no workaround yet)'}</>,
    });
  }
  // Changes going ahead on it (submitted, approved, in progress), soonest first.
  for (const cr of [...changes].sort((a, b) => (a.planned_start || '').localeCompare(b.planned_start || ''))) {
    const mine = cr.cis.find((x) => x.ci_id === ci.id);
    attention.push({
      kind: 'change',
      title: cr.status === 'in_progress' ? 'Change in progress' : 'Planned change',
      body: <><a href={'#/change-requests?view=all&sel=' + cr.id}>{cr.ref} {cr.title}</a>: {windowText(cr.planned_start, cr.planned_end)}{cr.status === 'in_progress' ? '' : ' (' + crStatusLabel(cr.status).toLowerCase() + ')'}{mine && mine.outage !== 'none' ? ', ' + outageLabel(mine.outage).toLowerCase() + ' expected' : ''}</>,
    });
  }
  const proposed = proposals?.proposals || [];
  if (proposed.length) {
    attention.push({
      kind: 'proposal',
      title: 'No component yet for',
      body: <>{proposed.length > 1 ? proposed.length + ' services: ' : ''}{proposed.slice(0, 3).map((p) => p.display_name || p.name).join(', ')}{proposed.length > 3 ? ', …' : ''}. <a href={'#/proposals?ci=' + ci.id}>Review</a></>,
    });
  }
  const undeclared = (edgeDrift?.relationships || []).reduce((n, r) => n + r.undeclared.length, 0);
  if (undeclared) {
    attention.push({
      kind: 'undeclared',
      title: undeclared === 1 ? 'Undeclared dependency' : undeclared + ' undeclared dependencies',
      body: <>observed connections with no intended edge. <button type="button" className="link-btn" onClick={() => choose('relationships')}>Review</button></>,
    });
  }

  function choose(t: Tab) {
    setTab(t);
    pushParams({ at: t === 'overview' ? '' : t });
  }

  const retire = async () => {
    if (!(await host.ask({
      title: 'Retire ' + ci.name + '?',
      body: 'It stays in ngcdb with its history but leaves the inventory. A collector that still sees it will make it active again.',
      confirmLabel: 'Retire',
      danger: true,
    }))) return;
    try {
      await host.api('/cis/' + ci.id + '?source=ui', { method: 'DELETE' });
      host.changed();
      host.go('#/cis/' + ci.id, 'Retired ' + ci.name + '.');
    } catch (e) {
      setError(e);
    }
  };
  const copyId = () => {
    navigator.clipboard?.writeText(ci.id).then(() => { setCopied(true); setTimeout(() => setCopied(false), 1200); }, () => {});
  };

  const relCount = new Set(data.rels.map((r) => (r.from_ci === ci.id ? r.to_ci : r.from_ci))).size;
  return (
    <div className="r-page r-ci">
      <Crumbs trail={[['CIs', '#/cis'], [typeLabel(type, ci.type), '#/cis?type=' + encodeURIComponent(ci.type)], [ci.name, null]]} />
      <Head
        title={ci.name}
        badge={<StatusBadge status={ci.status} />}
        sub={<a href={'#/types/' + encodeURIComponent(ci.type)}>{typeLabel(type, ci.type)}</a>}
        extra={<button type="button" className="btn btn-quiet" onClick={copyId} title="Copy this CI's ID for the API or ngcdbctl">{copied ? 'Copied' : 'Copy ID'}</button>}
        danger={ci.status !== 'retired' ? <button type="button" className="btn btn-danger-quiet" onClick={retire}>Retire</button> : null}
        primary={<a className="btn btn-primary" href={'#/cis/' + ci.id + '/edit'}>Edit</a>}
      />
      <Facts facts={facts} />
      <NeedsAttention items={attention} />
      <Tabs
        label="CI sections"
        value={tab}
        onChange={choose}
        tabs={[
          { id: 'overview', label: 'Overview' },
          { id: 'relationships', label: 'Relationships', count: relCount },
          { id: 'impact', label: 'Impact' },
          { id: 'changes', label: 'Changes' },
          { id: 'more', label: 'More' },
        ]}
      />
      <div role="tabpanel" id={'panel-' + tab} aria-labelledby={'tab-' + tab} className="r-panel">
        {tab === 'overview' ? <Overview data={data} relTypeByName={relTypeByName} factKeys={factKeys} onRelationships={() => choose('relationships')} /> : null}
        {tab === 'relationships' ? <RelationshipsTab host={host} data={data} relTypeByName={relTypeByName} edgeDrift={edgeDrift} reload={load} /> : null}
        {tab === 'impact' ? <ImpactTab host={host} ci={ci} /> : null}
        {tab === 'changes' ? <ChangesTab host={host} data={data} /> : null}
        {tab === 'more' ? <MoreTab host={host} ci={ci} /> : null}
      </div>
    </div>
  );
}
