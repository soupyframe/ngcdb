// SPDX-License-Identifier: AGPL-3.0-only

// Rendered is GET /api/cis/{id}/config for one CI: the contexts applied,
// in merge order, and every leaf variable with the layer that set it.
// Rows set by the context named highlight are marked. CIChoice picks the
// CI to render.
import { useEffect, useState } from 'react';
import type { Host } from '../host';
import { Value } from '../ui/Value';
import { ErrorBox } from '../ui/parts';
import { CIPicker } from '../whatif/CIPicker';
import type { CI } from '../impact';
import { atPointer, ctxHref, pointerTokens, scopeText, type RenderedConfig } from './model';

export function Rendered({ host, ciId, highlight }: { host: Host; ciId: string; highlight: string }) {
  const [cfg, setCfg] = useState<RenderedConfig | null>(null);
  const [error, setError] = useState<unknown>(null);
  useEffect(() => {
    let live = true;
    setCfg(null);
    setError(null);
    host.api<RenderedConfig>('/cis/' + ciId + '/config').then((c) => { if (live) setCfg(c); }, (e) => { if (live) setError(e); });
    return () => { live = false; };
  }, [host, ciId]);
  if (error) return <ErrorBox error={error} />;
  if (!cfg) return <p className="loading" role="status">Rendering…</p>;

  const applied = cfg.contexts || [];
  const mine = 'context:' + highlight;
  const prov = cfg.provenance || {};
  const leaves = Object.keys(prov).filter((p) => p !== '/ngcdb' && !p.startsWith('/ngcdb/')).sort();
  const hits = leaves.filter((p) => prov[p] === mine).length;
  const appliesHere = applied.some((a) => a.name === highlight);
  const setBy = (src: string) => (src.startsWith('context:')
    ? <a href={ctxHref(src.slice(8))}>context {src.slice(8)}</a>
    : <span title={src}>{src.startsWith('intended:') ? 'intended value (' + src.slice(9) + ')' : src}</span>);

  return (
    <div className="rendered-config">
      <p className="r-summary">
        {appliesHere
          ? (hits ? <>Applies to <a href={'#/cis/' + cfg.ci.id}>{cfg.ci.name}</a> and sets {hits} value{hits === 1 ? '' : 's'}.</>
            : <>Applies to <a href={'#/cis/' + cfg.ci.id}>{cfg.ci.name}</a>, but later layers override everything it sets.</>)
          : <strong>Doesn't apply to <a href={'#/cis/' + cfg.ci.id}>{cfg.ci.name}</a>: its scope doesn't match.</strong>}
      </p>
      <div className="legend">
        Layers, first to last:{' '}
        {applied.length ? (
          <ol className="chips layers">
            {applied.map((a) => (
              <li key={a.name} className={a.name === highlight ? 'here' : undefined}>
                <a href={ctxHref(a.name)}>{a.name}</a> <span className="muted">{a.scope_kind === 'instance' ? 'instance ' + cfg.ci.name : scopeText(a)}, {a.weight}</span>
              </li>
            ))}
          </ol>
        ) : <span className="muted">no contexts match;</span>}
        {' '}then its intended values.
      </div>
      {leaves.length === 0 ? <p className="r-empty">No variables.</p> : (
        <div className="table-wrap">
          <table className="r-table">
            <thead><tr><th scope="col">Variable</th><th scope="col">Value</th><th scope="col">Set by</th></tr></thead>
            <tbody>
              {leaves.map((p) => (
                <tr key={p} className={prov[p] === mine ? 'is-here' : undefined}>
                  <td className="mono">{pointerTokens(p).join('.')}</td>
                  <td className="value"><Value v={atPointer(cfg.vars, p)} /></td>
                  <td className="r-sub">{setBy(prov[p])}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {cfg.vars?.ngcdb ? (
        <details className="r-raw">
          <summary>The reserved ngcdb variable (set by ngcdb)</summary>
          <pre className="json">{JSON.stringify(cfg.vars.ngcdb, null, 2)}</pre>
        </details>
      ) : null}
    </div>
  );
}

// CIChoice shows the chosen CI by name with a way to change it, or a
// search box over every CI.
export function CIChoice({ host, chosen, onChange, label }: { host: Host; chosen: string; onChange(id: string): void; label: string }) {
  const [cis, setCis] = useState<CI[] | null>(null);
  const [extra, setExtra] = useState<CI | null>(null);
  useEffect(() => {
    let live = true;
    host.cis<CI>().then((a) => { if (live) setCis(a.cis); }, () => { if (live) setCis([]); });
    return () => { live = false; };
  }, [host]);
  const ci = cis?.find((c) => c.id === chosen) || (extra?.id === chosen ? extra : undefined);
  // A CI past the snapshot (or just made) is fetched on its own.
  useEffect(() => {
    if (!chosen || !cis || cis.some((c) => c.id === chosen)) return;
    let live = true;
    host.api<CI>('/cis/' + chosen).then((c) => { if (live) setExtra(c); }, () => {});
    return () => { live = false; };
  }, [host, chosen, cis]);

  if (chosen) {
    return (
      <div className="field">
        <span className="label">{label}</span>
        <div className="r-row">
          {ci ? <><a href={'#/cis/' + ci.id}>{ci.name}</a><span className="r-sub">{ci.type}</span></> : <span className="muted">Loading…</span>}
          <button type="button" className="btn btn-small" onClick={() => onChange('')}>Change</button>
        </div>
      </div>
    );
  }
  return <CIPicker cis={cis} exclude={new Set()} label={label} onPick={(c) => onChange(c.id)} />;
}
