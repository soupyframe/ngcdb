// SPDX-License-Identifier: AGPL-3.0-only

// The answer to "what if these CIs fail", as the What if page and a CI
// page's Impact tab both show it: tiles, the services and owners, the
// reported failures counted, then a graph by hops (or a list) with the
// chain to the selected CI. Detail CIs (x-ngcdb-detail, a host's ports)
// are folded into the CI they hang off unless showDetails is on, so the
// answer should be asked with details=include.
import { useEffect, useMemo, useState } from 'react';
import type { CI, ImpactResponse } from '../impact';
import { Segmented, Time, plural } from '../format';
import type { Host } from '../host';
import { ImpactGraph, chainOf, layout } from './ImpactGraph';

export type View = 'graph' | 'list';
const GRAPH_MAX = 300; // more CIs than this are listed, not drawn

// TypeDef is the part of GET /api/types this reads.
interface TypeDef {
  name: string;
  display_name?: string;
  attribute_schema?: Record<string, unknown>;
}

// RelType is the part of GET /api/relationship-types this reads.
export interface RelType {
  name: string;
  impact?: { direction?: string; mode?: string };
  attribute_schema?: { properties?: Record<string, Record<string, unknown>> };
}

// ImpactTypes is what an impact answer needs to know of the schema.
export interface ImpactTypes {
  relTypes: RelType[];
  detailTypes: Set<string>; // types whose schema sets x-ngcdb-detail
  typeLabel(t: string): string;
  detailLabel: string; // the detail types' display names, for "Show … CIs"
}

// useImpactTypes loads the CI and relationship types once.
export function useImpactTypes(host: Host): ImpactTypes {
  const [types, setTypes] = useState<TypeDef[]>([]);
  const [relTypes, setRelTypes] = useState<RelType[]>([]);
  useEffect(() => {
    let live = true;
    host.api<TypeDef[]>('/types').then((list) => { if (live) setTypes(list); }, () => {});
    host.api<RelType[]>('/relationship-types').then((list) => { if (live) setRelTypes(list); }, () => {});
    return () => { live = false; };
  }, [host]);
  return useMemo(() => {
    const detailTypes = new Set(types.filter((t) => t.attribute_schema?.['x-ngcdb-detail'] === true).map((t) => t.name));
    const m = new Map(types.map((t) => [t.name, t.display_name || t.name]));
    const typeLabel = (t: string) => m.get(t) || t;
    return { relTypes, detailTypes, typeLabel, detailLabel: [...detailTypes].map(typeLabel).join(', ') };
  }, [types, relTypes]);
}

// hasImpactMode reports whether a relationship type lets one edge set its
// own impact mode (a property marked x-ngcdb-impact-mode, as depends_on).
function hasImpactMode(rt: RelType | undefined): boolean {
  return Object.values(rt?.attribute_schema?.properties || {}).some((p) => p['x-ngcdb-impact-mode'] === true);
}

// fullModeLabel is the display name the type's schema gives the impact
// mode "full" (x-ngcdb-labels), else the value itself.
function fullModeLabel(rt: RelType | undefined): string {
  const p = Object.values(rt?.attribute_schema?.properties || {}).find((p) => p['x-ngcdb-impact-mode'] === true);
  const labels = p?.['x-ngcdb-labels'];
  return labels && typeof labels === 'object' && typeof (labels as Record<string, unknown>).full === 'string'
    ? (labels as Record<string, string>).full
    : 'full';
}

// summaryOf counts the affected CIs shown, keeping the named services of
// the full summary that are among them.
function summaryOf(shown: ImpactResponse['impacted'], all: ImpactResponse['summary']): ImpactResponse['summary'] {
  const ids = new Set(shown.map((a) => a.ci.id));
  const s = { ...all, total: shown.length, full: 0, degraded: 0, already_down: 0, by_type: {} as Record<string, number>, owners: [] as string[] };
  for (const a of shown) {
    if (a.impact === 'full') s.full++; else s.degraded++;
    if (a.already_down) s.already_down++;
    s.by_type[a.ci.type] = (s.by_type[a.ci.type] || 0) + 1;
    if (a.ci.owner && !s.owners.includes(a.ci.owner)) s.owners.push(a.ci.owner);
  }
  s.owners.sort();
  s.named = all.named.filter((n) => ids.has(n.id));
  return s;
}

function ImpactBadge({ impact }: { impact: 'full' | 'degraded' }) {
  return <span className={'badge ' + (impact === 'full' ? 'comp-fail' : 'drift')}>{impact === 'full' ? 'down' : 'degraded'}</span>;
}

function Tile({ n, label, sub, tone }: { n: number; label: string; sub?: string; tone?: string }) {
  return (
    <div className={'tile' + (tone ? ' tile-' + tone : '')}>
      <span className="tile-n">{n}</span>
      <span className="tile-label">{label}</span>
      {sub ? <span className="tile-sub">{sub}</span> : null}
    </div>
  );
}

export function ImpactAnswer({ res, busy, types, view, onView, showDetails, onShowDetails, onTakeDown, takeDownHref }: {
  res: ImpactResponse;
  busy?: boolean;
  types: ImpactTypes;
  view: View;
  onView(v: View): void;
  showDetails: boolean;
  onShowDetails(on: boolean): void;
  // "Take this down too" adds a CI to the question: onTakeDown on What
  // if, else a link to What if with it added (takeDownHref, a CI page).
  onTakeDown?(ci: CI): void;
  takeDownHref?(ci: CI): string;
}) {
  const [selected, setSelected] = useState('');
  const { relTypes, detailTypes, typeLabel, detailLabel } = types;
  const fold = useMemo(() => (showDetails ? new Set<string>() : detailTypes), [showDetails, detailTypes]);
  const graph = useMemo(() => layout(res, fold), [res, fold]);
  const listed = useMemo(() => res.impacted.filter((x) => !fold.has(x.ci.type)), [res, fold]);
  const foldedTotal = res.impacted.length - listed.length;
  // Drop a selection the new answer no longer holds.
  useEffect(() => {
    if (selected && !graph.byId.has(selected)) setSelected('');
  }, [graph, selected]);

  // Folded CIs go down with the CI they hang off: count only what is
  // shown, as the server's own default (details=omit) would.
  const sum = foldedTotal ? summaryOf(listed, res.summary) : res.summary;
  const byType = Object.entries(sum.by_type).sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]));
  const tooBig = listed.length > GRAPH_MAX;
  const sel = selected ? graph.byId.get(selected) : undefined;

  return (
    <>
      <div className={'tiles whatif-tiles' + (busy ? ' is-busy' : '')}>
        <Tile n={sum.total} label="Affected" sub={byType.slice(0, 3).map(([t, n]) => n + ' ' + t).join(', ') || 'nothing'} tone={sum.total ? '' : 'ok'} />
        <Tile n={sum.full} label="Down" sub="can't work without it" tone={sum.full ? 'bad' : 'ok'} />
        <Tile n={sum.degraded} label="Degraded" sub="lost redundancy or a part" tone={sum.degraded ? 'warn' : 'ok'} />
        {sum.already_down ? <Tile n={sum.already_down} label="Already down" sub="by reported failures" /> : null}
      </div>

      {sum.named.length ? (
        <div className="card whatif-named">
          <h2>Services</h2>
          <ul className="chips">
            {sum.named.map((s) => (
              <li key={s.id}><a href={'#/cis/' + s.id}>{s.name}</a> <ImpactBadge impact={s.impact} />{s.already_down ? <span className="muted"> already down</span> : null}</li>
            ))}
          </ul>
        </div>
      ) : null}
      {sum.owners.length ? <p className="muted">Owners to tell: {sum.owners.join(', ')}</p> : null}
      {res.assumed.length ? (
        <div className="notice">
          Also counted as down, because monitoring reported {plural(res.assumed.length, 'it', 'them')}:{' '}
          {res.assumed.map((a, i) => (
            <span key={a.ci.id + (a.on?.id || '') + a.source + (a.ref || '')}>
              {i ? ', ' : ''}<a href={'#/cis/' + a.ci.id}>{a.ci.name}</a>{a.on ? <> on <a href={'#/cis/' + a.on.id}>{a.on.name}</a></> : null} <span className="muted">({a.source}{a.ref ? ' ' + a.ref : ''}, <Time iso={a.reported_at} rel />)</span>
            </span>
          ))}
        </div>
      ) : null}

      {!sum.total ? (
        <p className="no-drift">✓ Nothing depends on {plural(res.start.length, 'this CI', 'these CIs')} through a relationship that carries impact.</p>
      ) : (
        <>
          <div className="filters">
            <Segmented<View> legend="Show" name="wi-view" value={tooBig ? 'list' : view} onChange={onView}
              options={[['graph', 'graph'], ['list', 'list']]} />
          </div>
          {tooBig && view === 'graph' ? <p className="muted">{listed.length} CIs are too many to draw; here they are as a list.</p> : null}
          {foldedTotal ? (
            <p className="muted">
              {foldedTotal} {detailLabel} {plural(foldedTotal, 'CI', 'CIs')} not drawn: each is counted on the CI it hangs off (+N).{' '}
              <button type="button" className="btn btn-small" onClick={() => onShowDetails(true)}>Show them</button>
            </p>
          ) : null}
          {view === 'graph' && !tooBig ? (
            <div className="card whatif-graph-card">
              <ImpactGraph res={res} fold={fold} typeLabel={typeLabel} selected={selected} onSelect={setSelected} />
              <p className="muted help">Select a CI to see how the failure reaches it.</p>
            </div>
          ) : (
            <div className="card table-wrap">
              <table className="stack rows">
                <thead><tr><th scope="col">Impact</th><th scope="col">CI</th><th scope="col" className="num">Hops</th><th scope="col">Reached through</th><th scope="col">Owner</th></tr></thead>
                <tbody>
                  {listed.map((x) => {
                    const from = graph.byId.get(x.via.ci)?.ci;
                    return (
                      <tr key={x.ci.id} className={x.ci.id === selected ? 'is-sel' : undefined} onClick={() => setSelected(x.ci.id === selected ? '' : x.ci.id)}>
                        <td data-label="Impact"><ImpactBadge impact={x.impact} />{x.already_down ? <div className="muted">already down</div> : null}</td>
                        <td data-label="CI"><a href={'#/cis/' + x.ci.id}>{x.ci.name}</a> <span className="muted">{x.ci.type}</span></td>
                        <td data-label="Hops" className="num">{x.depth}</td>
                        <td data-label="Reached through"><span className="mono">{x.via.relationship}</span> {from ? from.name : x.via.ci}</td>
                        <td data-label="Owner">{x.ci.owner || <span className="muted">—</span>}</td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}

          {sel && !sel.start ? (
            <div className="card whatif-detail">
              <h2><a href={'#/cis/' + sel.ci.id}>{sel.ci.name}</a> <span className="muted">{sel.ci.type}</span> <ImpactBadge impact={sel.affected!.impact} /></h2>
              {sel.folded.size ? (
                <p className="muted">Also takes down {[...sel.folded].map(([t, k]) => `${k} ${typeLabel(t)}`).join(', ')}, not drawn.</p>
              ) : null}
              <p className="muted">How the failure reaches it:</p>
              <ol className="pv-list path">
                {[...chainOf(graph.byId, sel.ci.id)].reverse().map((id) => {
                  const n = graph.byId.get(id)!;
                  return (
                    <li key={id}>
                      {n.start ? <strong>{n.ci.name}</strong> : <a href={'#/cis/' + id}>{n.ci.name}</a>}
                      {' '}<span className="muted">{n.ci.type}</span>
                      {n.start ? <span className="muted"> fails</span> : <> <span className="mono rel">{n.affected!.via.relationship}</span> <ImpactBadge impact={n.affected!.impact} /></>}
                    </li>
                  );
                })}
              </ol>
              {sel.affected!.groups?.map((g) => (
                <p key={g.relationship} className="muted">
                  Redundant over <span className="mono">{g.relationship}</span>: {g.down} of {g.members} down, {g.members - g.down} left.
                </p>
              ))}
              {(() => {
                // A CI left degraded by an edge that could say "can't run
                // without it": point at the page where that edge is set.
                const a = sel.affected!;
                const rt = relTypes.find((t) => t.name === a.via.relationship);
                if (a.impact !== 'degraded' || a.groups?.some((g) => g.members > 1) || !hasImpactMode(rt)) return null;
                const from = graph.byId.get(a.via.ci)?.ci;
                const holder = rt?.impact?.direction === 'from_to' && from ? from : sel.ci;
                return (
                  <p className="notice">
                    Only degraded through <span className="mono">{a.via.relationship}</span>. If {sel.ci.name} can't
                    run without {from ? from.name : 'it'}, set that dependency's impact to "{fullModeLabel(rt)}" in{' '}
                    <a href={'#/cis/' + holder.id + '?at=relationships'}>{holder.name}</a>'s relationships.
                  </p>
                );
              })()}
              {sel.ci.owner ? <p className="muted">Owner: {sel.ci.owner}</p> : null}
              <div className="form-actions">
                {onTakeDown ? <button type="button" className="btn" onClick={() => onTakeDown(sel.ci)}>Take this down too</button>
                  : takeDownHref ? <a className="btn" href={takeDownHref(sel.ci)}>Take this down too</a> : null}
                <a className="btn" href={'#/cis/' + sel.ci.id}>Open the CI</a>
              </div>
            </div>
          ) : null}
        </>
      )}
    </>
  );
}
