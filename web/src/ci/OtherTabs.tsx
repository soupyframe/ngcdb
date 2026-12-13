// SPDX-License-Identifier: AGPL-3.0-only

// The CI page's Impact and More tabs (Changes is in ChangesTab.tsx). Each
// loads its data when it is opened.
import { useEffect, useState } from 'react';
import type { Host } from '../host';
import { Time, scalarText } from '../format';
import type { ImpactResponse } from '../impact';
import { Card, ErrorBox } from '../ui/parts';
import { ImpactAnswer, useImpactTypes, type View } from '../whatif/ImpactAnswer';
import type { CI } from './model';

// useLoad GETs path, again when it changes (showing nothing loaded meanwhile).
export function useLoad<T>(host: Host, path: string): { data: T | null; error: unknown } {
  const [data, setData] = useState<T | null>(null);
  const [error, setError] = useState<unknown>(null);
  useEffect(() => {
    let live = true;
    setData(null);
    setError(null);
    host.api<T>(path).then((d) => { if (live) setData(d); }).catch((e) => { if (live) setError(e); });
    return () => { live = false; };
  }, [host, path]);
  return { data, error };
}

// ImpactTab is What if… for this CI alone: the same answer (tiles,
// services, the graph or list, and how the failure reaches each CI), with
// What if… one click away to add more CIs or change how far to follow.
export function ImpactTab({ host, ci }: { host: Host; ci: CI }) {
  const types = useImpactTypes(host);
  const [view, setView] = useState<View>('graph');
  const [showDetails, setShowDetails] = useState(false);
  // details=include: ports are folded into what they hang off, or shown.
  const { data, error } = useLoad<ImpactResponse>(host, '/cis/' + ci.id + '/impact?details=include');
  return (
    <Card
      title={'If ' + ci.name + ' fails'}
      actions={<a className="btn btn-small" href={'#/impact?ci=' + ci.id}>Open in What if…</a>}
    >
      {error ? <ErrorBox error={error} />
        : !data ? <p className="muted">Working out the impact…</p>
          : (
            <div className="whatif-result">
              <ImpactAnswer res={data} types={types} view={view} onView={setView}
                showDetails={showDetails} onShowDetails={setShowDetails}
                takeDownHref={(c) => '#/impact?ci=' + ci.id + ',' + c.id} />
            </div>
          )}
    </Card>
  );
}

interface Config { vars: Record<string, unknown>; provenance: Record<string, string>; contexts: { name: string }[] }
interface Pkg { name: string; version: string; arch?: string; source: string; first_seen: string }

export function MoreTab({ host, ci }: { host: Host; ci: CI }) {
  const cfg = useLoad<Config>(host, '/cis/' + ci.id + '/config');
  const pkgs = useLoad<Pkg[]>(host, '/cis/' + ci.id + '/packages');
  const [filter, setFilter] = useState('');
  const vars = cfg.data ? Object.entries(cfg.data.vars).filter(([k]) => k !== 'ngcdb').sort(([a], [b]) => a.localeCompare(b)) : [];
  const list = (pkgs.data || []).filter((p) => !filter || p.name.toLowerCase().includes(filter.toLowerCase()));
  return (
    <>
      <Card
        title="Rendered config"
        count={vars.length}
        actions={<a className="btn btn-small" href={'#/contexts/new?scope_kind=instance&scope_value=' + ci.id}>Add a context for it</a>}
      >
        {cfg.error ? <ErrorBox error={cfg.error} /> : !cfg.data ? <p className="muted">Loading…</p> : vars.length === 0 ? (
          <p className="r-empty">No variables: no config context matches it and it has no intended values.</p>
        ) : (
          <div className="table-wrap">
            <table className="r-table">
              <thead><tr><th scope="col">Variable</th><th scope="col">Value</th><th scope="col">Set by</th></tr></thead>
              <tbody>
                {vars.map(([k, v]) => (
                  <tr key={k}>
                    <td className="mono">{k}</td>
                    <td className="mono">{typeof v === 'object' && v !== null ? JSON.stringify(v) : scalarText(v)}</td>
                    <td className="r-sub">{(cfg.data!.provenance['/' + k] || '').replace(/^intended:/, 'intended value · ').replace(/^context:/, 'context ')}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      <Card title="Packages" count={pkgs.data?.length}>
        {pkgs.error ? <ErrorBox error={pkgs.error} /> : !pkgs.data ? <p className="muted">Loading…</p> : pkgs.data.length === 0 ? (
          <p className="r-empty">No packages reported. ngcdb-agent and Ansible facts send them.</p>
        ) : (
          <>
            <label className="r-filter">
              <span className="visually-hidden">Filter packages</span>
              <input type="search" placeholder="Filter by name" value={filter} onChange={(e) => setFilter(e.target.value)} />
            </label>
            <div className="table-wrap">
              <table className="r-table">
                <thead><tr><th scope="col">Package</th><th scope="col">Version</th><th scope="col">Source</th><th scope="col">Since</th></tr></thead>
                <tbody>
                  {list.slice(0, 500).map((p) => (
                    <tr key={p.name + p.version + p.arch + p.source}>
                      <td><a href={'#/packages?name=' + encodeURIComponent(p.name)}>{p.name}</a></td>
                      <td className="mono">{p.version}{p.arch ? ' · ' + p.arch : ''}</td>
                      <td>{p.source}</td>
                      <td><Time iso={p.first_seen} rel /></td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            {list.length > 500 ? <p className="r-quiet">Showing 500 of {list.length}; filter to narrow.</p> : null}
          </>
        )}
      </Card>
    </>
  );
}
