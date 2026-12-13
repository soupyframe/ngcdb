// SPDX-License-Identifier: AGPL-3.0-only

// The overview (#/): what is in ngcdb, and does anything need attention?
// Needs attention (drift, stale CIs, CIs failing a policy, each with a
// link to its list), then a tile per CI type that has CIs; types with
// none fold into one line.
import { Fragment, useEffect, useState, type ReactNode } from 'react';
import type { Host } from '../host';
import { typeLabel, type CIType } from '../schema';
import type { CI } from '../ci/model';
import { Card, Empty, ErrorBox, Head, NeedsAttention, type Attention } from '../ui/parts';

interface PolicyResult {
  policy: string;
  failed: number;
  failures?: { ci: { id: string } }[] | null;
}
interface ComplianceReport { policies?: PolicyResult[] | null }

interface Loaded {
  types: CIType[];
  cis: CI[];
  truncated: boolean;
  // compliance is null when it could not be checked (an older server).
  compliance: ComplianceReport | null;
}

interface TypeCount { total: number; stale: number; retired: number; drift: number }

// countByType tallies the snapshot per type, as the sidebar does: drift leaves
// retired CIs out.
export function countByType(cis: CI[]): Map<string, TypeCount> {
  const by = new Map<string, TypeCount>();
  for (const c of cis) {
    let t = by.get(c.type);
    if (!t) by.set(c.type, (t = { total: 0, stale: 0, retired: 0, drift: 0 }));
    t.total++;
    if (c.status === 'stale') t.stale++;
    if (c.status === 'retired') t.retired++;
    if (c.status !== 'retired' && (c.drift || []).length) t.drift++;
  }
  return by;
}

const cisText = (n: number, more: string) => n + more + (n === 1 && !more ? ' CI' : ' CIs');

export function Overview({ host }: { host: Host }) {
  const [data, setData] = useState<Loaded | null>(null);
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    document.title = 'Overview · ngcdb';
    let live = true;
    Promise.all([
      host.api<CIType[]>('/types'),
      host.cis<CI>(),
      host.api<ComplianceReport>('/compliance').catch(() => null),
    ]).then(([types, all, compliance]) => {
      if (live) setData({ types, cis: all.cis, truncated: all.truncated, compliance });
    }).catch((e) => { if (live) setError(e); });
    return () => { live = false; };
  }, [host]);

  useEffect(() => {
    if (data) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus();
  }, [data]);

  if (error) return <ErrorBox error={error} />;
  if (!data) return <p className="muted">Loading the overview…</p>;

  const { types, cis, truncated, compliance } = data;
  // Past one page of CIs every count is a lower bound.
  const more = truncated ? '+' : '';
  const by = countByType(cis);
  const none: TypeCount = { total: 0, stale: 0, retired: 0, drift: 0 };
  const countOf = (t: CIType) => by.get(t.name) || none;
  const sorted = [...types].sort((x, y) => countOf(y).total - countOf(x).total || typeLabel(x).localeCompare(typeLabel(y)));
  const used = sorted.filter((t) => countOf(t).total);
  const unused = sorted.filter((t) => !countOf(t).total);

  // byType lists the types holding some of a count, each linking to that
  // type's list with the same filter.
  const byType = (key: 'drift' | 'stale', filter: string): ReactNode => {
    const parts = used.filter((t) => countOf(t)[key]);
    if (parts.length < 2) return null;
    return (
      <span className="muted">
        {' ('}
        {parts.map((t, i) => (
          <Fragment key={t.name}>
            {i ? ', ' : ''}
            <a href={'#/cis?type=' + encodeURIComponent(t.name) + '&' + filter}>{typeLabel(t)} {countOf(t)[key]}</a>
          </Fragment>
        ))}
        )
      </span>
    );
  };

  const drifting = used.reduce((n, t) => n + countOf(t).drift, 0);
  const stale = used.reduce((n, t) => n + countOf(t).stale, 0);
  const policies = compliance?.policies || [];
  const failingPolicies = policies.filter((p) => p.failed > 0);
  const failingCIs = new Set(failingPolicies.flatMap((p) => (p.failures || []).map((f) => f.ci.id))).size;

  const attention: Attention[] = [];
  if (drifting) {
    attention.push({
      kind: 'drift',
      title: 'Drift',
      body: <><a href="#/cis?drift=1">{cisText(drifting, more)}</a> where intended and observed differ{byType('drift', 'drift=1')}</>,
    });
  }
  if (stale) {
    attention.push({
      kind: 'stale',
      title: 'Stale',
      body: <><a href="#/cis?status=stale">{cisText(stale, more)}</a> no collector reports any more{byType('stale', 'status=stale')}</>,
    });
  }
  if (failingCIs) {
    attention.push({
      kind: 'policy',
      title: failingPolicies.length === 1 ? 'Fails a policy' : 'Fails ' + failingPolicies.length + ' policies',
      body: (
        <>
          <a href="#/compliance">{cisText(failingCIs, '')}</a> {failingCIs === 1 ? 'fails' : 'fail'}{failingPolicies.length > 1 ? ':' : ''}{' '}
          {failingPolicies.map((p, i) => (
            <Fragment key={p.policy}>
              {i ? ', ' : ''}
              <a href={'#/compliance?sel=' + encodeURIComponent(p.policy)}>{p.policy}</a>
              {failingPolicies.length > 1 ? <span className="muted"> ({p.failed})</span> : null}
            </Fragment>
          ))}
        </>
      ),
    });
  }

  // With nothing to attend to, one muted line says what was checked.
  const allClear = [
    'no drift',
    'no stale CIs',
    compliance === null ? 'compliance could not be checked'
      : policies.length ? (policies.length === 1 ? 'the policy passes' : 'all ' + policies.length + ' policies pass')
        : 'no policies',
  ];

  return (
    <div className="r-page r-overview-page">
      <Head
        title="Overview"
        sub={cisText(cis.length, more) + ' of ' + types.length + (types.length === 1 ? ' type' : ' types')}
        extra={types.length ? <a className="btn" href="#/hosts/new">Add a host</a> : undefined}
        primary={types.length ? <a className="btn btn-primary" href="#/cis/new">New CI</a> : undefined}
      />
      {attention.length ? <NeedsAttention items={attention} />
        : cis.length ? <p className="r-quiet">Nothing needs attention: {allClear.join(', ')}.</p> : null}
      {!types.length ? (
        <Empty>No CI types yet. Apply a schema pack: <code>ngcdbctl schema apply schema-packs/infra</code></Empty>
      ) : !used.length ? (
        <Empty>No CIs yet. <a href="#/hosts/new">Add a host</a> by installing the agent on it, let another collector report, or make one with New CI.</Empty>
      ) : (
        <Card title="CIs by type">
          <div className="tiles">
            {used.map((t) => {
              const n = countOf(t);
              const notes = [n.drift ? n.drift + ' drifting' : '', n.stale ? n.stale + ' stale' : '', n.retired ? n.retired + ' retired' : ''].filter(Boolean).join(' · ');
              return (
                <a key={t.name} className={'tile' + (n.drift || n.stale ? ' tile-warn' : '')} href={'#/cis?type=' + encodeURIComponent(t.name)}>
                  <span className="tile-n">{n.total + more}</span>
                  <span className="tile-label">{typeLabel(t)}</span>
                  {notes ? <span className="tile-sub">{notes}</span> : null}
                </a>
              );
            })}
          </div>
          {unused.length ? (
            <p className="r-quiet">
              No CIs yet{truncated ? ' in the first ' + cis.length : ''}:{' '}
              {unused.map((t, i) => (
                <Fragment key={t.name}>
                  {i ? ', ' : ''}
                  <a href={'#/cis?type=' + encodeURIComponent(t.name)}>{typeLabel(t)}</a>
                </Fragment>
              ))}
            </p>
          ) : null}
        </Card>
      )}
    </div>
  );
}
