// SPDX-License-Identifier: AGPL-3.0-only

// Pieces the compliance list and the policy editor share: the
// requirements a CI fails, a policy's history (loaded when opened) and the
// deleted policies with Restore.
import { useState, type ReactNode, type SyntheticEvent } from 'react';
import type { Host } from '../host';
import { Time, actorText, scalarText } from '../format';
import type { Schema } from '../schema';
import { Value } from '../ui/Value';
import { Count, ErrorBox, StatusBadge } from '../ui/parts';
import type { Change } from '../ci/model';
import { coveredTypes, requireProp, type DeletedPolicy, type FailedRequirement, type Link } from './model';

export const UI_SOURCE = 'ui';
const HISTORY_LIMIT = 200;

export function policyHref(name: string): string {
  return '#/compliance?sel=' + encodeURIComponent(name);
}

// CILink is a CI by name, its type in grey and its status when not active.
export function CILink({ ci, href, newTab }: { ci: Link; href?: string; newTab?: boolean }) {
  return (
    <>
      <a href={href || '#/cis/' + ci.id} target={newTab ? '_blank' : undefined} rel={newTab ? 'noopener' : undefined}>{ci.name}</a>
      {' '}<span className="r-sub">{ci.type}</span>
      {ci.status !== 'active' ? <> <StatusBadge status={ci.status} /></> : null}
    </>
  );
}

// FailedList shows the require filters a CI fails, each with the value it
// was compared with (rendered as the attribute's schema says); a
// require_any group as "none of", each alternative with its value.
export function FailedList({ failed, props }: { failed: FailedRequirement[]; props: Record<string, Schema> }) {
  const value = (fr: FailedRequirement) => (
    <div className="sub value">
      value: {fr.value === null || fr.value === undefined ? <span className="muted">none</span> : <Value v={fr.value} p={requireProp(fr.require, props)} />}
    </div>
  );
  return (
    <ul className="pv-list">
      {failed.map((fr) => (
        <li key={fr.require}>
          {fr.any_of && fr.any_of.length ? (
            <>
              <span className="r-sub">none of:</span>
              <ul className="pol-anyof">
                {fr.any_of.map((alt) => <li key={alt.require}><code>{alt.require}</code>{value(alt)}</li>)}
              </ul>
            </>
          ) : <><code>{fr.require}</code>{value(fr)}</>}
        </li>
      ))}
    </ul>
  );
}

// RequireWords is a policy's requirements in plain words, each with its
// filter in a tooltip, joined "a, b and either c or d": every item must
// hold, and an item of several words is a group of which one must.
export function RequireWords({ items }: { items: { words: string; filter: string }[][] }) {
  const shown = items.filter((g) => g.length);
  const one = (w: { words: string; filter: string }, i: number) => <code key={i} title={w.filter}>{w.words}</code>;
  return (
    <>
      {shown.map((g, i) => (
        <span key={i}>
          {i ? (i === shown.length - 1 ? ' and ' : ', ') : ''}
          {g.length === 1 ? one(g[0], 0) : (
            <>
              {g.length === 2 ? 'either ' : 'one of '}
              {g.map((w, j) => <span key={j}>{j ? (j === g.length - 1 ? ' or ' : ', ') : ''}{one(w, j)}</span>)}
            </>
          )}
        </span>
      ))}
    </>
  );
}

const OP: Record<string, string> = { create: 'Created', update: 'Changed', delete: 'Deleted' };

// PolicyHistory is a policy's history, folded and loaded when opened. It
// follows the name across a delete and restore.
export function PolicyHistory({ host, name }: { host: Host; name: string }) {
  const [state, setState] = useState<{ list?: Change[]; error?: unknown } | null>(null);
  const [open, setOpen] = useState<Set<number>>(new Set());
  const load = (ev: SyntheticEvent<HTMLDetailsElement>) => {
    if (!ev.currentTarget.open || state) return;
    setState({});
    host.api<Change[]>('/policies/' + encodeURIComponent(name) + '/history?limit=' + HISTORY_LIMIT)
      .then((list) => setState({ list }), (error) => setState({ error }));
  };
  const toggle = (id: number) => setOpen((s) => {
    const n = new Set(s);
    if (n.has(id)) n.delete(id); else n.add(id);
    return n;
  });
  const entries = state?.list ? [...state.list].sort((a, b) => b.id - a.id) : null;
  return (
    <details className="pol-history" onToggle={load}>
      <summary>History{entries ? <Count n={entries.length >= HISTORY_LIMIT ? 'latest ' + HISTORY_LIMIT : entries.length} /> : null}</summary>
      {state?.error ? <ErrorBox error={state.error} /> : !entries ? <p className="muted" role="status">Loading history…</p> : entries.length === 0 ? (
        <p className="r-empty">No changes recorded.</p>
      ) : (
        <ol className="pol-timeline">
          {entries.map((c) => (
            <li key={c.id}>
              <button type="button" className="pol-tl-row" aria-expanded={open.has(c.id)} onClick={() => toggle(c.id)}>
                <Time iso={c.at} rel />
                <strong>{OP[c.op] || c.op}</strong>
                {c.op === 'update' ? <span className="r-sub">{c.diff.map((d) => d.field).join(', ')}</span> : null}
              </button>
              {open.has(c.id) ? (
                <div className="pol-tl-body">
                  <p className="r-quiet">By {actorText(c.actor)} through {c.source}, <Time iso={c.at} />.</p>
                  <ul className="pol-diff">
                    {c.diff.flatMap((d) => diffLines(d.field, d.old, d.new))}
                  </ul>
                </div>
              ) : null}
            </li>
          ))}
        </ol>
      )}
    </details>
  );
}

// diffLines is one field's change: a filter list as the filters removed
// and added, anything else as old → new.
function diffLines(field: string, old: unknown, now: unknown): ReactNode[] {
  if (Array.isArray(old) || Array.isArray(now)) {
    const o = (Array.isArray(old) ? old : []).map(scalarText);
    const n = (Array.isArray(now) ? now : []).map(scalarText);
    return [
      ...o.filter((x) => !n.includes(x)).map((x) => <li key={field + '-' + x}><span className="r-sub">{field}</span> <span className="diff-old mono">− {x}</span></li>),
      ...n.filter((x) => !o.includes(x)).map((x) => <li key={field + '+' + x}><span className="r-sub">{field}</span> <span className="diff-new mono">+ {x}</span></li>),
    ];
  }
  const text = (v: unknown) => (v === undefined || v === null || v === '' ? <span className="muted">none</span> : scalarText(v));
  return [
    <li key={field}>
      <span className="r-sub">{field}</span>{' '}
      {old !== undefined ? <><span className="diff-old">{text(old)}</span> → </> : null}
      <span className="diff-new">{text(now)}</span>
    </li>,
  ];
}

// DeletedPolicies lists the deleted policies whose names are free, each
// with Restore, which opens the editor with its last definition. Folded:
// it is needed rarely.
export function DeletedPolicies({ host, deleted }: { host: Host; deleted: DeletedPolicy[] }) {
  if (!deleted.length) return null;
  return (
    <details className="r-card pol-deleted" id="deleted-policies">
      <summary>Deleted policies <Count n={deleted.length} /></summary>
      <ul className="pv-list">
        {deleted.map((d) => (
          <li key={d.definition.name}>
            <div className="pol-deleted-row">
              <span>
                <span className="mono">{d.definition.name}</span>
                {coveredTypes(d.definition).length ? <span className="muted"> · {coveredTypes(d.definition).join(', ')}</span> : null}
              </span>
              <a className="btn btn-small" href={'#/compliance/new?restore=' + encodeURIComponent(d.definition.name)}>Restore…</a>
            </div>
            {d.definition.description ? <div className="sub">{d.definition.description}</div> : null}
            <div className="sub muted">
              Deleted <Time iso={d.deleted_at} rel /> by <span className="mono">{actorText(d.actor)}</span> through <span className="mono">{d.source}</span>
            </div>
            <PolicyHistory host={host} name={d.definition.name} />
          </li>
        ))}
      </ul>
    </details>
  );
}

// deletePolicy asks, then deletes; its last definition stays in the
// change log, so it can be restored. Returns an error to show, or null.
export async function deletePolicy(host: Host, name: string): Promise<unknown> {
  const ok = await host.ask({
    title: 'Delete policy ' + name + '?',
    danger: true,
    confirmLabel: 'Delete policy',
    body: 'Its results stop at once. You can restore it from "Deleted policies" on the Compliance page.',
  });
  if (!ok) return null;
  try {
    await host.api('/policies/' + encodeURIComponent(name) + '?source=' + UI_SOURCE, { method: 'DELETE' });
  } catch (e) {
    return e;
  }
  host.changed();
  host.go('#/compliance', 'Deleted policy ' + name + '.');
  return null;
}
