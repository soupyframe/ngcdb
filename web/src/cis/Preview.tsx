// SPDX-License-Identifier: AGPL-3.0-only

// The CI list's preview pane: what is this CI and is anything wrong with
// it, from the list's own data (no request of its own). What it is linked
// to and what its failure reaches are a click away: Impact and Changes
// open those tabs of the CI page.
import { keyLabel, orderedKeys, propsOf, typeLabel, type CIType } from '../schema';
import { Value } from '../ui/Value';
import { NeedsAttention, StatusBadge, type Attention } from '../ui/parts';
import { Time } from '../format';
import { effective, type CI } from '../ci/model';

const PREVIEW_ROWS = 14; // attributes listed before "N more on the CI page"

export function CIPreview({ ci, type }: { ci: CI; type?: CIType }) {
  const props = propsOf(type);
  const attrs = ci.attributes || {};
  const drift = ci.drift || [];
  const driftKeys = new Set(drift.flatMap((d) => [d.key, d.observed_key]));
  // Only keys with a value: unset ones are on the CI page (guide §1.2).
  const keys = orderedKeys(type, Object.keys(attrs)).filter((k) => effective(attrs[k]) !== undefined);
  const page = '#/cis/' + ci.id;

  const attention: Attention[] = drift.map((d) => ({
    kind: 'drift',
    title: keyLabel(d.key, props[d.key]).replace(/^./, (c) => c.toUpperCase()),
    body: <>intended <Value v={d.intended} p={props[d.key]} />, observed <Value v={d.observed} p={props[d.observed_key] || props[d.key]} /></>,
  }));
  if (ci.status === 'stale') {
    attention.push({ kind: 'stale', title: 'Stale', body: <>collectors stopped reporting it (last change <Time iso={ci.updated_at} rel />)</> });
  }

  return (
    <div className="r-pv">
      <h2 className="r-pv-name">{ci.name}</h2>
      <div className="r-pv-sub">
        <a href={'#/types/' + encodeURIComponent(ci.type)}>{typeLabel(type, ci.type)}</a>
        <StatusBadge status={ci.status} />
        {ci.owner ? <span>owner {ci.owner}</span> : null}
      </div>
      <div className="r-pv-actions">
        <a className="btn btn-primary btn-small" href={page}>Open</a>
        <a className="btn btn-small" href={page + '/edit'}>Edit</a>
        <a className="btn btn-small" href={page + '?at=impact'}>Impact</a>
        <a className="btn btn-small" href={page + '?at=changes'}>Changes</a>
      </div>
      {(ci.tags || []).length ? <ul className="chips">{ci.tags!.map((t) => <li key={t}>{t}</li>)}</ul> : null}
      <NeedsAttention items={attention} />
      {keys.length ? (
        <dl className="r-attrs r-pv-attrs">
          {keys.slice(0, PREVIEW_ROWS).map((k) => (
            <div key={k} className={'r-attr' + (driftKeys.has(k) ? ' is-drift' : '')}>
              <dt title={k}>{keyLabel(k, props[k])}</dt>
              <dd><Value v={effective(attrs[k])} p={props[k]} /></dd>
            </div>
          ))}
        </dl>
      ) : (
        <p className="r-empty">No attribute values yet.</p>
      )}
      {keys.length > PREVIEW_ROWS ? <p className="r-quiet"><a href={page}>{keys.length - PREVIEW_ROWS} more on the CI page</a></p> : null}
    </div>
  );
}
