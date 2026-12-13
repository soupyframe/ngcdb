// SPDX-License-Identifier: AGPL-3.0-only

// CIFinder finds CIs to add to a list (a change request's CIs, a known
// error's affected CIs): a search over the shell's CI snapshot narrowed by
// type, environment and status, each match added with a click or all at
// once. "With its parts" adds a whole component: the CI and what it is
// built from (GET /api/cis/{id}/upstream: its applications, their VMs, the
// servers those run on), as a tree to untick what isn't in scope; each part
// is added through the component (via).
import { useEffect, useMemo, useState, type ReactNode } from 'react';
import type { Host } from '../host';
import { effective, type CI } from '../ci/model';
import { typeLabel, type CIType } from '../schema';
import type { CI as GraphCI } from '../impact';

export interface Found { id: string; via?: string }

interface Nearby { ci: GraphCI; depth: number; via?: { relationship: string; ci: string } }
interface UpstreamResult { start: GraphCI; cis: Nearby[] }

const SHOWN = 100;
const ADD_ALL_MAX = 500;
type StatusFilter = 'current' | 'any' | 'active' | 'planned' | 'stale' | 'retired';
const STATUS_OPTIONS: [StatusFilter, string][] = [
  ['current', 'Not retired'], ['active', 'Active'], ['planned', 'Planned'], ['stale', 'Stale'], ['retired', 'Retired'], ['any', 'Any'],
];

function envOf(c: CI): string {
  const v = effective(c.attributes?.environment);
  return typeof v === 'string' ? v : '';
}

export function CIFinder({ host, idPrefix, chosen, onAdd, error, parts = true }: {
  host: Host;
  idPrefix: string;
  chosen: Set<string>;
  onAdd(items: Found[]): void;
  error?: string;
  parts?: boolean; // offer "With its parts"
}) {
  const [all, setAll] = useState<CI[] | null>(null);
  const [types, setTypes] = useState<CIType[]>([]);
  const [loadErr, setLoadErr] = useState('');
  const [needle, setNeedle] = useState('');
  const [type, setType] = useState('');
  const [env, setEnv] = useState('');
  const [status, setStatus] = useState<StatusFilter>('current');
  const [expanding, setExpanding] = useState<CI | null>(null);

  useEffect(() => {
    let live = true;
    host.cis<CI>().then(
      (r) => { if (live) setAll([...r.cis].sort((a, b) => a.name.localeCompare(b.name, undefined, { numeric: true }) || a.type.localeCompare(b.type))); },
      (e: Error) => { if (live) setLoadErr(e.message); },
    );
    host.api<CIType[]>('/types').then((r) => { if (live) setTypes(r || []); }, () => {});
    return () => { live = false; };
  }, [host]);

  const typeByName = useMemo(() => new Map(types.map((t) => [t.name, t])), [types]);
  const label = (t: string) => typeLabel(typeByName.get(t), t);
  // Filter options from what exists: types and environments with CIs.
  const counts = useMemo(() => {
    const byType = new Map<string, number>();
    const envs = new Set<string>();
    for (const c of all || []) {
      byType.set(c.type, (byType.get(c.type) || 0) + 1);
      const e = envOf(c);
      if (e) envs.add(e);
    }
    return { byType, envs: [...envs].sort() };
  }, [all]);

  const n = needle.trim().toLowerCase();
  const filtering = !!(n || type || env || status !== 'current');
  const matches = useMemo(() => (filtering ? (all || []).filter((c) =>
    !chosen.has(c.id)
    && (!type || c.type === type)
    && (!env || envOf(c) === env)
    && (status === 'any' || (status === 'current' ? c.status !== 'retired' : c.status === status))
    && (!n || (c.name + ' ' + c.type + ' ' + label(c.type)).toLowerCase().includes(n))) : []),
  [all, chosen, type, env, status, n, filtering, typeByName]);
  const shown = matches.slice(0, SHOWN);

  const id = (s: string) => idPrefix + '-' + s;
  return (
    <div className="ci-finder">
      <div className="ci-finder-filters">
        <div className="field form-field ci-finder-q">
          <label htmlFor={id('q')}>Add a CI</label>
          <input id={id('q')} type="search" placeholder="Filter by name or type" autoComplete="off" aria-describedby={id('help')}
            value={needle} onChange={(e) => setNeedle(e.target.value)} />
        </div>
        <div className="field form-field">
          <label htmlFor={id('type')}>Type</label>
          <select id={id('type')} value={type} onChange={(e) => setType(e.target.value)}>
            <option value="">Any type</option>
            {[...counts.byType.entries()].sort((a, b) => label(a[0]).localeCompare(label(b[0]))).map(([t, k]) => (
              <option key={t} value={t}>{label(t)} ({k})</option>
            ))}
          </select>
        </div>
        {counts.envs.length ? (
          <div className="field form-field">
            <label htmlFor={id('env')}>Environment</label>
            <select id={id('env')} value={env} onChange={(e) => setEnv(e.target.value)}>
              <option value="">Any</option>
              {counts.envs.map((e) => <option key={e} value={e}>{e}</option>)}
            </select>
          </div>
        ) : null}
        <div className="field form-field">
          <label htmlFor={id('status')}>CI status</label>
          <select id={id('status')} value={status} onChange={(e) => setStatus(e.target.value as StatusFilter)}>
            {STATUS_OPTIONS.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
          </select>
        </div>
      </div>
      <div id={id('help')} className="help ci-finder-help">
        {loadErr ? 'Could not load CIs: ' + loadErr
          : !all ? 'Loading CIs…'
          : filtering ? (
            <>
              {matches.length + (matches.length === 1 ? ' CI matches' : ' CIs match') + (matches.length > shown.length ? ' (first ' + SHOWN + ' shown)' : '') + '.'}
              {matches.length > 1 && matches.length <= ADD_ALL_MAX ? (
                <> <button type="button" className="link-btn" onClick={() => onAdd(matches.map((c) => ({ id: c.id })))}>Add all {matches.length}</button></>
              ) : null}
            </>
          )
          : 'Type part of a name, or pick a type or environment, then add from the list.'}
      </div>
      {error ? <div className="field-error">{error}</div> : null}
      {shown.length ? (
        <ul className="ke-matches ci-finder-matches">
          {shown.map((c) => (
            <li key={c.id}>
              <button type="button" className="link-btn" onClick={() => onAdd([{ id: c.id }])}>{c.name}</button>
              <span className="r-sub"> {label(c.type)}{envOf(c) ? ', ' + envOf(c) : ''}{c.status !== 'active' ? ', ' + c.status : ''}</span>
              {parts ? (
                <button type="button" className="link-btn ci-finder-parts" aria-label={'Add ' + c.name + ' with its parts'}
                  onClick={() => setExpanding(c)}>With its parts…</button>
              ) : null}
            </li>
          ))}
        </ul>
      ) : null}
      {expanding ? (
        <PartsPanel key={expanding.id} host={host} root={expanding} chosen={chosen} label={label}
          onClose={() => setExpanding(null)}
          onAdd={(items) => { onAdd(items); setExpanding(null); }} />
      ) : null}
    </div>
  );
}

// PartsPanel shows a component and what it is built from as a tree (each
// part under the CI it was reached from), all ticked, to add at once.
function PartsPanel({ host, root, chosen, label, onAdd, onClose }: {
  host: Host;
  root: CI;
  chosen: Set<string>;
  label(t: string): string;
  onAdd(items: Found[]): void;
  onClose(): void;
}) {
  const [depth, setDepth] = useState(4);
  const [res, setRes] = useState<UpstreamResult | null>(null);
  const [error, setError] = useState('');
  const [off, setOff] = useState<Set<string>>(new Set());
  useEffect(() => {
    let live = true;
    setRes(null);
    host.api<UpstreamResult>('/cis/' + root.id + '/upstream?depth=' + depth).then(
      (r) => { if (live) setRes(r); },
      (e: Error) => { if (live) setError(e.message); },
    );
    return () => { live = false; };
  }, [host, root.id, depth]);

  const kids = useMemo(() => {
    const m = new Map<string, Nearby[]>();
    if (!res) return m;
    const ids = new Set(res.cis.map((n) => n.ci.id));
    for (const n of res.cis) {
      // A part reached through a left-out CI (a port) hangs off the root.
      const parent = n.via && ids.has(n.via.ci) ? n.via.ci : root.id;
      m.set(parent, [...(m.get(parent) || []), n]);
    }
    for (const list of m.values()) list.sort((a, b) => a.ci.name.localeCompare(b.ci.name, undefined, { numeric: true }));
    return m;
  }, [res, root.id]);

  const parts = res ? res.cis.filter((n) => !chosen.has(n.ci.id)) : [];
  const picked = parts.filter((n) => !off.has(n.ci.id));
  const toggle = (cid: string) => setOff((s) => {
    const next = new Set(s);
    if (next.has(cid)) next.delete(cid); else next.add(cid);
    return next;
  });
  const add = () => onAdd([
    ...(chosen.has(root.id) ? [] : [{ id: root.id }]),
    ...picked.map((n) => ({ id: n.ci.id, via: root.id })),
  ]);
  const tree = (parent: string, level: number): ReactNode => {
    const list = kids.get(parent);
    if (!list?.length) return null;
    return (
      <ul className="ci-parts-tree" role={level === 0 ? 'tree' : 'group'} aria-label={level === 0 ? 'Parts of ' + root.name : undefined}>
        {list.map((n) => {
          const already = chosen.has(n.ci.id);
          return (
            <li key={n.ci.id} role="treeitem" aria-selected={!already && !off.has(n.ci.id)}>
              <label>
                <input type="checkbox" checked={already || !off.has(n.ci.id)} disabled={already} onChange={() => toggle(n.ci.id)} />
                {' '}{n.ci.name} <span className="r-sub">{label(n.ci.type)}{already ? ', already added' : ''}</span>
              </label>
              {tree(n.ci.id, level + 1)}
            </li>
          );
        })}
      </ul>
    );
  };

  return (
    <section className="ci-parts" aria-label={root.name + ' with its parts'}>
      <div className="ci-parts-head">
        <strong>{root.name}</strong> <span className="r-sub">{label(root.type)}</span> and what it is built from
      </div>
      {error ? <div className="field-error" role="alert">{error}</div> : !res ? <p className="help" role="status">Finding its parts…</p> : (
        <>
          {res.cis.length ? tree(root.id, 0) : (
            <p className="help">ngcdb knows of nothing it is built from: link its applications and hosts to it (depends on, deployed on) to pick them here.</p>
          )}
          <div className="ci-parts-actions">
            <button type="button" className="btn btn-primary btn-small" onClick={add}>
              Add {root.name}{picked.length ? ' and ' + picked.length + (picked.length === 1 ? ' part' : ' parts') : ''}
            </button>
            {parts.length ? (
              <button type="button" className="link-btn" onClick={() => setOff(off.size ? new Set() : new Set(parts.map((n) => n.ci.id)))}>
                {off.size ? 'Tick all' : 'Untick all'}
              </button>
            ) : null}
            {depth < 10 && res.cis.some((n) => n.depth === depth) ? (
              <button type="button" className="link-btn" onClick={() => setDepth(Math.min(10, depth + 2))}>Look deeper</button>
            ) : null}
            <button type="button" className="btn btn-small" onClick={onClose}>Close</button>
          </div>
        </>
      )}
    </section>
  );
}
