// SPDX-License-Identifier: AGPL-3.0-only

// The CI page's Overview tab: the attributes that are set (one value when
// intended and observed agree, both when they drift), the unset ones
// folded, and beside them the CI's direct links by impact.
import { useState } from 'react';
import { keyLabel, orderedKeys, propsOf, type RelType } from '../schema';
import { Value, same } from '../ui/Value';
import { Time } from '../format';
import type { Loaded } from './CIPage';
import { bandsOf, edgeMode, type AttrState, type Band, type CILink } from './model';

function Row({ k, st, p, drifts }: { k: string; st: AttrState; p?: Record<string, unknown>; drifts: boolean }) {
  const i = st.intended;
  const o = st.observed;
  const prov = (s: { source: string; updated_at: string }, kind: string) => kind + ' · ' + s.source + ' · ' + new Date(s.updated_at).toLocaleString();
  let value;
  if (i && o && !drifts && same(i.value, o.value)) {
    value = <><Value v={i.value} p={p} /> <span className="r-mark" title={prov(o, 'observed')}>✓ observed</span></>;
  } else if (i && o && drifts) {
    value = (
      <>
        <Value v={i.value} p={p} />
        <span className="r-tag r-tag-warn" title={prov(o, 'observed')}>observed <Value v={o.value} p={p} /></span>
      </>
    );
  } else if (i) {
    value = <><Value v={i.value} p={p} /> <span className="r-mark" title={prov(i, 'intended')}>intended</span></>;
  } else if (o) {
    value = <span title={prov(o, 'observed')}><Value v={o.value} p={p} /></span>;
  }
  const others = st.other_sources || [];
  return (
    <div className={'r-attr' + (drifts ? ' is-drift' : '')}>
      <dt title={k}>{keyLabel(k, p)}</dt>
      <dd>
        {value}
        {others.length ? <span className="r-mark" title={others.map((x) => x.kind + ' · ' + x.source + ': ' + JSON.stringify(x.value)).join('\n')}>+{others.length} {others.length === 1 ? 'source' : 'sources'}</span> : null}
      </dd>
    </div>
  );
}

export function Overview({ data, relTypeByName, factKeys, onRelationships }: {
  data: Loaded;
  relTypeByName: Map<string, RelType>;
  factKeys: string[];
  onRelationships(): void;
}) {
  const { ci, type } = data;
  const props = propsOf(type);
  const attrs = ci.attributes || {};
  const [showUnset, setShowUnset] = useState(false);
  const driftKeys = new Set((ci.drift || []).flatMap((d) => [d.key, d.observed_key]));
  // A fact shown in the tiles isn't repeated here (guide §1.3), unless it drifts.
  const inFacts = new Set(factKeys.filter((k) => !driftKeys.has(k)));
  const keys = orderedKeys(type, [...Object.keys(props), ...Object.keys(attrs)]).filter((k) => !inFacts.has(k));
  // An observed-only key that an intended key is compared with
  // (x-ngcdb-observed-as) is shown on that key's row, not its own.
  const shownWith = new Set(Object.entries(props)
    .filter(([ik, p]) => typeof p['x-ngcdb-observed-as'] === 'string' && attrs[ik]?.intended)
    .map(([, p]) => p['x-ngcdb-observed-as'] as string));
  const set = keys.filter((k) => attrs[k] && !(shownWith.has(k) && !attrs[k].intended));
  const unset = keys.filter((k) => !attrs[k]);

  return (
    <div className="r-overview">
      <section className="r-card" aria-label="Attributes">
        <dl className="r-attrs">
          {!inFacts.has('owner') && ci.owner ? <div className="r-attr"><dt>Owner</dt><dd>{ci.owner}</dd></div> : null}
          {(ci.tags || []).length ? <div className="r-attr"><dt>Tags</dt><dd>{(ci.tags || []).join(', ')}</dd></div> : null}
          {set.map((k) => {
            const p = props[k];
            const obsAs = typeof p?.['x-ngcdb-observed-as'] === 'string' ? (p['x-ngcdb-observed-as'] as string) : k;
            // Drift against another observed key: show that value beside this one.
            const st = obsAs !== k && attrs[obsAs]?.observed ? { ...attrs[k], observed: attrs[obsAs].observed } : attrs[k];
            return <Row key={k} k={k} st={st} p={p} drifts={driftKeys.has(k)} />;
          })}
          {showUnset ? unset.map((k) => (
            <div key={k} className="r-attr is-unset"><dt title={k}>{keyLabel(k, props[k])}</dt><dd className="muted">not set</dd></div>
          )) : null}
        </dl>
        {!set.length && !ci.owner ? <p className="r-empty">No attribute values yet. Collectors fill them in, or Edit sets intended ones.</p> : null}
        {unset.length ? (
          <button type="button" className="link-btn r-unset-toggle" onClick={() => setShowUnset(!showUnset)}>
            {showUnset ? 'Hide unset attributes' : unset.length + ' unset ' + (unset.length === 1 ? 'attribute' : 'attributes')}
          </button>
        ) : null}
        <p className="r-quiet">Created <Time iso={ci.created_at} rel />, last changed <Time iso={ci.updated_at} rel />.</p>
      </section>
      <RelPanel data={data} relTypeByName={relTypeByName} onRelationships={onRelationships} />
    </div>
  );
}

interface Linked { id: string; o?: CILink; soft: boolean; hard: boolean; labels: Set<string> }
const FOLD = 8;

// RelPanel lists the CI's direct links on two sides by impact (guide §6):
// name and type, hard dependencies unmarked, a grey "soft" tag on soft
// ones; links that carry no impact are counted, not listed.
export function RelPanel({ data, relTypeByName, onRelationships }: { data: Loaded; relTypeByName: Map<string, RelType>; onRelationships(): void }) {
  const { ci, rels, names, types } = data;
  const [open, setOpen] = useState<Record<string, boolean>>({});
  // CIs of x-ngcdb-detail types (a host's ports) are counted, not listed,
  // as What if… folds them.
  const detail = new Map(types.filter((t) => t.attribute_schema?.['x-ngcdb-detail'] === true).map((t) => [t.name, t]));
  const folded = new Map<string, Set<string>>();
  const bands: Record<Band, Map<string, Linked>> = { up: new Map(), down: new Map(), none: new Map() };
  for (const r of rels) {
    const rt = relTypeByName.get(r.type);
    const other = r.from_ci === ci.id ? r.to_ci : r.from_ci;
    const o = names.get(other);
    if (o?.status === 'retired') continue;
    if (o && detail.has(o.type)) {
      folded.set(o.type, (folded.get(o.type) || new Set()).add(other));
      continue;
    }
    for (const b of bandsOf(r, ci.id, rt)) {
      const m = bands[b];
      if (!m.has(other)) m.set(other, { id: other, o, soft: false, hard: false, labels: new Set() });
      const l = m.get(other)!;
      l.labels.add(r.from_ci === ci.id ? r.type : rt?.inverse_name || r.type);
      if (edgeMode(r, rt) === 'degraded') l.soft = true;
      else l.hard = true;
    }
  }
  const list = (b: Band, title: string) => {
    const items = [...bands[b].values()].sort((x, y) => (x.o?.name || '').localeCompare(y.o?.name || ''));
    if (!items.length) return null;
    const shown = open[b] ? items : items.slice(0, FOLD);
    return (
      <div className="r-rel-group">
        <div className="r-rel-title">{title}</div>
        <ul>
          {shown.map((l) => (
            <li key={l.id} title={[...l.labels].map((s) => s.replace(/_/g, ' ')).join(', ') + (l.soft && !l.hard ? ' · soft dependency' : '')}>
              <a href={'#/cis/' + l.id}>{l.o?.name || 'unknown CI'}</a>
              <span className="r-rel-type">
                {l.o?.type || ''}
                {l.soft && !l.hard ? <span className="r-tag r-tag-soft">soft</span> : null}
              </span>
            </li>
          ))}
        </ul>
        {items.length > shown.length ? (
          <button type="button" className="link-btn" onClick={() => setOpen({ ...open, [b]: true })}>+{items.length - shown.length} more</button>
        ) : null}
      </div>
    );
  };
  const up = list('up', 'Can break it');
  const down = list('down', 'It can break');
  const none = bands.none.size;
  return (
    <aside className="r-card r-relpanel" aria-label="Direct relationships">
      {up}
      {down}
      {!up && !down ? <p className="r-empty">Nothing it depends on or that depends on it.</p> : null}
      {[...folded.entries()].map(([t, ids]) => (
        <p key={t} className="r-quiet">{ids.size} {(detail.get(t)?.display_name || t)}{ids.size === 1 ? '' : 's'} not listed.</p>
      ))}
      {none ? <p className="r-quiet">{none} other {none === 1 ? 'link' : 'links'} with no impact.</p> : null}
      <button type="button" className="link-btn" onClick={onRelationships}>All relationships</button>
    </aside>
  );
}
