// SPDX-License-Identifier: AGPL-3.0-only

// The "What if" page (#/impact?ci=ID[,ID…]): pick CIs to take down and see
// what their failure affects (GET /api/impact), as a graph by hops or a
// list, with a summary for an incident or a change request. The answer
// updates on every change; the URL holds the question, so it can be shared.
import { useEffect, useMemo, useState } from 'react';
import type { CI, ImpactResponse } from '../impact';
import { PageHead, Segmented } from '../format';
import { replaceParams, type Host } from '../host';
import { CIPicker } from './CIPicker';
import { ImpactAnswer, useImpactTypes, type View } from './ImpactAnswer';

type Kind = '' | 'intended' | 'observed';
const DEPTHS = ['3', '5', '10', '20', '50'];

function idsOf(q: URLSearchParams): string[] {
  return (q.get('ci') || '').split(',').map((s) => s.trim().toLowerCase()).filter(Boolean);
}

export function WhatIf({ host }: { host: Host }) {
  const [ids, setIds] = useState<string[]>(() => idsOf(host.query));
  const [kind, setKind] = useState<Kind>(() => (['intended', 'observed'].includes(host.query.get('kind') || '') ? host.query.get('kind') as Kind : ''));
  const [depth, setDepth] = useState(() => (DEPTHS.includes(host.query.get('depth') || '') ? host.query.get('depth')! : '10'));
  const [reported, setReported] = useState(() => host.query.get('failures') !== 'ignore');
  const [view, setView] = useState<View>(() => (host.query.get('view') === 'list' ? 'list' : 'graph'));
  const [showDetails, setShowDetails] = useState(() => host.query.get('details') === '1');
  const types = useImpactTypes(host);
  const [cis, setCIs] = useState<CI[] | null>(null);
  const [res, setRes] = useState<ImpactResponse | null>(null);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    document.title = 'What if · ngcdb';
    document.querySelector<HTMLElement>('#main h1')?.focus({ preventScroll: true });
  }, []);

  // Every CI once, for the picker and for the names of the starts.
  useEffect(() => {
    let live = true;
    host.api<CI[]>('/cis?limit=5000').then((list) => { if (live) setCIs(list); }, () => { if (live) setCIs([]); });
    return () => { live = false; };
  }, [host]);
  const ciById = useMemo(() => new Map((cis || []).map((c) => [c.id, c])), [cis]);

  // Types whose schema sets x-ngcdb-detail (a host's ports) are left out
  // of the picker unless asked for.
  const { detailTypes, detailLabel } = types;
  const pickable = useMemo(() => (cis ? cis.filter((c) => showDetails || !detailTypes.has(c.type)) : null), [cis, showDetails, detailTypes]);

  // The question lives in the URL, so the page can be shared or reloaded.
  useEffect(() => {
    replaceParams({
      ci: ids.join(','),
      kind,
      depth: depth === '10' ? '' : depth,
      failures: reported ? '' : 'ignore',
      view: view === 'graph' ? '' : view,
      details: showDetails ? '1' : '',
    });
  }, [ids, kind, depth, reported, view, showDetails]);

  // Ask the server again whenever the question changes; a newer answer wins.
  useEffect(() => {
    if (!ids.length) { setRes(null); setError(''); return; }
    let live = true;
    setBusy(true);
    // Ask for detail CIs too (the server leaves them out by default): the
    // page folds them into the CI they hang off, or shows them.
    const p = new URLSearchParams({ ci: ids.join(','), depth, details: 'include' });
    if (kind) p.set('kind', kind);
    if (!reported) p.set('failures', 'ignore');
    host.api<ImpactResponse>('/impact?' + p).then(
      (r) => { if (live) { setRes(r); setError(''); setBusy(false); } },
      (e: Error) => { if (live) { setError(e.message); setBusy(false); } },
    );
    return () => { live = false; };
  }, [host, ids, kind, depth, reported]);

  const add = (c: CI) => setIds((cur) => (cur.includes(c.id) ? cur : [...cur, c.id]));
  const remove = (id: string) => setIds((cur) => cur.filter((x) => x !== id));
  const chosen = useMemo(() => new Set(ids), [ids]);
  const startName = (id: string) => res?.start.find((c) => c.id === id) || ciById.get(id);

  return (
    <>
      <PageHead
        title="What if…"
        sub="Pick the CIs that fail and see what that affects, by each relationship type's impact rule. Nothing is written: this only asks."
      />
      <div className="whatif">
        <section className="card whatif-controls" aria-labelledby="wi-q">
          <div className="ctl-group">
            <h2 id="wi-q">Take down</h2>
            {ids.length ? (
              <ul className="chips whatif-starts">
                {ids.map((id) => {
                  const c = startName(id);
                  return (
                    <li key={id}>
                      {c ? <><a href={'#/cis/' + id}>{c.name}</a> <span className="muted">{c.type}</span></> : <span className="mono">{id}</span>}
                      <button type="button" className="chip-x" aria-label={'Remove ' + (c ? c.name : id)} onClick={() => remove(id)}>×</button>
                    </li>
                  );
                })}
              </ul>
            ) : <p className="muted">Nothing yet.</p>}
            <CIPicker cis={pickable} exclude={chosen} onPick={add} label={ids.length ? 'And also' : 'A CI'} />
            {ids.length ? <button type="button" className="btn btn-small" onClick={() => setIds([])}>Clear</button> : null}
          </div>

          <div className="ctl-group">
            <h2>Follow</h2>
            <Segmented<Kind> legend="Edges" name="wi-kind" value={kind} onChange={setKind}
              options={[['', 'all'], ['intended', 'intended'], ['observed', 'observed']]} />
            <div className="field">
              <label htmlFor="wi-depth">Hops at most</label>
              <select id="wi-depth" value={depth} onChange={(e) => setDepth(e.target.value)}>
                {DEPTHS.map((d) => <option key={d} value={d}>{d}</option>)}
              </select>
            </div>
            <label className="whatif-check">
              <input type="checkbox" checked={reported} onChange={(e) => setReported(e.target.checked)} />
              <span>Count failures monitoring has reported (the other half of a pair already down)</span>
            </label>
            {detailTypes.size ? (
              <label className="whatif-check">
                <input type="checkbox" checked={showDetails} onChange={(e) => setShowDetails(e.target.checked)} />
                <span>Show {detailLabel} CIs (otherwise counted on the CI they hang off, as +N)</span>
              </label>
            ) : null}
          </div>
        </section>

        <section className="whatif-result" aria-live="polite" aria-busy={busy}>
          {!ids.length ? (
            <div className="card">
              <p>Pick a CI to take down: a hypervisor, a switch, a database or a load balancer. Add more to see what fails when they go together, such as both nodes of a pair.</p>
              <p className="muted">A CI page's Impact section shows the same for that CI alone.</p>
            </div>
          ) : error ? (
            <div className="error-box" role="alert"><strong>Could not work out the impact. </strong>{error}</div>
          ) : !res ? (
            <p className="loading" role="status">Following relationships…</p>
          ) : (
            <ImpactAnswer res={res} busy={busy} types={types} view={view} onView={setView}
              showDetails={showDetails} onShowDetails={setShowDetails} onTakeDown={add} />
          )}
        </section>
      </div>
    </>
  );
}
