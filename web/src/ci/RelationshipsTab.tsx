// SPDX-License-Identifier: AGPL-3.0-only

// The CI page's Relationships tab: every edge with its kind and source,
// the impact of an intended dependency (set here), add (inline) and
// remove for intended edges, and dependencies observed but not declared.
// Edges to CIs of x-ngcdb-detail types (a host's ports) are folded into one
// row per relationship and type, opened in place, as What if… folds them.
import { useState } from 'react';
import type { Host } from '../host';
import { Time } from '../format';
import { impactModeKey, labelOf, typeLabel, type RelType } from '../schema';
import { Card, ErrorBox } from '../ui/parts';
import { AddRelationship } from '../ciform/AddRelationship';
import type { Loaded } from './CIPage';
import { edgeMode, relLabel, words, type EdgeDrift, type Rel } from './model';

// How an edge's impact mode reads where it can't be changed here.
const MODE_WORD: Record<string, string> = { full: 'hard', redundant: 'redundant group', none: '—' };

function ImpactCell({ host, r, rt, label, otherName, reload }: { host: Host; r: Rel; rt: RelType; label: string; otherName: string; reload(): void }) {
  const key = r.kind === 'intended' ? impactModeKey(rt) : null;
  const mode = edgeMode(r, rt);
  const prop = key ? rt.attribute_schema!.properties![key] : undefined;
  const name = (v: string) => labelOf(prop, v) || words(v);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  if (!key || !prop) {
    if (mode === 'degraded') return <span className="r-tag r-tag-soft">soft</span>;
    return <span className="muted">{MODE_WORD[mode] || words(mode)}</span>;
  }
  const current = r.attributes && typeof r.attributes[key] === 'string' ? (r.attributes[key] as string) : '';
  const def = rt.impact?.mode;
  const change = async (v: string) => {
    const attrs = { ...(r.attributes || {}) };
    if (v) attrs[key] = v;
    else delete attrs[key];
    setBusy(true);
    setError(null);
    try {
      await host.api('/relationships/' + r.id, { method: 'PATCH', body: { attributes: attrs } });
      host.changed();
      reload();
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
      <select
        className="r-select"
        aria-label={'Impact of ' + label + ' ' + otherName}
        value={current}
        disabled={busy}
        onChange={(e) => change(e.target.value)}
      >
        <option value="">Default{def ? ': ' + name(def) : ''}</option>
        {(prop.enum as string[]).map((v) => <option key={v} value={v}>{name(v)}</option>)}
      </select>
      {error ? <ErrorBox error={error} /> : null}
    </>
  );
}

export function RelationshipsTab({ host, data, relTypeByName, edgeDrift, reload }: {
  host: Host;
  data: Loaded;
  relTypeByName: Map<string, RelType>;
  edgeDrift: EdgeDrift | null;
  reload(): void;
}) {
  const { ci, rels, names } = data;
  const [error, setError] = useState<unknown>(null);
  const [adding, setAdding] = useState(host.query.get('add') === '1');
  const [note, setNote] = useState('');
  const [open, setOpen] = useState<Set<string>>(new Set());
  const sorted = [...rels].sort((a, b) => relLabel(a, ci.id, relTypeByName.get(a.type)).localeCompare(relLabel(b, ci.id, relTypeByName.get(b.type)))
    || (names.get(a.from_ci === ci.id ? a.to_ci : a.from_ci)?.name || '').localeCompare(names.get(b.from_ci === ci.id ? b.to_ci : b.from_ci)?.name || ''));

  const remove = async (r: Rel, label: string, otherName: string) => {
    if (!(await host.ask({
      title: 'Remove this relationship?',
      body: 'The intended relationship "' + label + '" between ' + ci.name + ' and ' + otherName + '. The change log keeps a record of it.',
      confirmLabel: 'Remove',
      danger: true,
    }))) return;
    setNote('');
    try {
      await host.api('/relationships/' + r.id + '?source=ui', { method: 'DELETE' });
      host.changed();
      reload();
    } catch (e) {
      setError(e);
    }
  };
  const declare = async (rel: string, from: string, to: string) => {
    setNote('');
    try {
      await host.api('/relationships', { method: 'POST', body: { type: rel, from_ci: from, to_ci: to, kind: 'intended', source: 'ui' } });
      host.changed();
      reload();
    } catch (e) {
      setError(e);
    }
  };

  // Rows in order, with the edges to detail CIs gathered under the first of
  // each (relationship, type), when there are two or more of them.
  const detail = new Map(data.types.filter((t) => t.attribute_schema?.['x-ngcdb-detail'] === true).map((t) => [t.name, t]));
  const groupOf = (r: Rel): string | null => {
    const o = names.get(r.from_ci === ci.id ? r.to_ci : r.from_ci);
    return o && detail.has(o.type) ? relLabel(r, ci.id, relTypeByName.get(r.type)) + '|' + o.type : null;
  };
  const groups = new Map<string, Rel[]>();
  for (const r of sorted) {
    const g = groupOf(r);
    if (g) groups.set(g, [...(groups.get(g) || []), r]);
  }
  type Item = { rel: Rel } | { group: string; rels: Rel[] };
  const items: Item[] = [];
  for (const r of sorted) {
    const g = groupOf(r);
    const members = g ? groups.get(g)! : [];
    if (!g || members.length < 2) items.push({ rel: r });
    else if (members[0] === r) items.push({ group: g, rels: members });
  }
  const toggle = (g: string) => setOpen((s) => {
    const n = new Set(s);
    if (n.has(g)) n.delete(g); else n.add(g);
    return n;
  });
  const row = (r: Rel, inGroup = false) => {
    const rt = relTypeByName.get(r.type);
    const otherId = r.from_ci === ci.id ? r.to_ci : r.from_ci;
    const o = names.get(otherId);
    const label = relLabel(r, ci.id, rt);
    const otherName = o?.name || 'unknown CI';
    return (
      <tr key={r.id} className={inGroup ? 'r-fold-member' : undefined}>
        <td>{inGroup ? <span className="visually-hidden">{words(label)}</span> : words(label)}</td>
        <td><a href={'#/cis/' + otherId}>{otherName}</a> <span className="r-sub">{o?.type}</span></td>
        <td>{rt ? <ImpactCell host={host} r={r} rt={rt} label={label} otherName={otherName} reload={reload} /> : null}</td>
        <td><span title={'source ' + r.source}>{r.kind}</span></td>
        <td><Time iso={r.last_seen} rel /></td>
        <td className="r-cell-actions">
          {r.kind === 'intended' ? <button type="button" className="btn btn-small" onClick={() => remove(r, label, otherName)}>Remove</button> : null}
        </td>
      </tr>
    );
  };

  const undeclared = (edgeDrift?.relationships || []).flatMap((s) => s.undeclared.map((p) => ({ rel: s.relationship, ...p })));
  const unseen = (edgeDrift?.relationships || []).flatMap((s) => s.unseen.map((p) => ({ rel: s.relationship, ...p })));
  return (
    <>
      {error ? <ErrorBox error={error} /> : null}
      {note ? <p className="r-notice" role="status">{note}</p> : null}
      {adding ? (
        <Card title="Add a relationship">
          <AddRelationship
            host={host}
            ci={ci}
            relTypes={data.relTypes}
            rels={rels}
            types={data.types}
            onAdded={(msg) => { setAdding(false); setNote(msg); host.changed(); reload(); }}
            onCancel={() => setAdding(false)}
          />
        </Card>
      ) : null}
      {undeclared.length ? (
        <Card title="Observed but not declared" count={undeclared.length}>
          <p className="r-quiet">
            Connections collectors see that have no intended edge. Declaring one adds it as intended.
            {' '}<a href={'#/dependencies?ci=' + ci.id}>Review them</a> to see why each is proposed, set its impact, or dismiss it.
          </p>
          <ul className="r-list">
            {undeclared.map((p) => (
              <li key={p.rel + p.from.id + p.to.id} className="r-row">
                <a href={'#/cis/' + p.from.id}>{p.from.name}</a>
                <span className="mono r-sub">{p.rel}</span>
                <a href={'#/cis/' + p.to.id}>{p.to.name}</a>
                <span className="r-sub">{p.to.type}{p.guessed ? ' · a guess' : ''}</span>
                <button type="button" className="btn btn-small" onClick={() => declare(p.rel, p.from.id, p.to.id)}>Declare</button>
              </li>
            ))}
          </ul>
        </Card>
      ) : null}
      <Card
        title="Relationships"
        count={rels.length}
        actions={adding ? null : <button type="button" className="btn btn-small" onClick={() => { setAdding(true); setNote(''); }}>Add a relationship</button>}
      >
        {rels.length === 0 ? <p className="r-empty">No relationships yet.</p> : (
          <div className="table-wrap">
            <table className="r-table">
              <thead>
                <tr>
                  <th scope="col">Relationship</th>
                  <th scope="col">CI</th>
                  <th scope="col">Impact</th>
                  <th scope="col">Kind</th>
                  <th scope="col">Last seen</th>
                  <th scope="col"><span className="visually-hidden">Actions</span></th>
                </tr>
              </thead>
              <tbody>
                {items.flatMap((it) => {
                  if ('rel' in it) return [row(it.rel)];
                  const [label, type] = it.group.split('|');
                  const isOpen = open.has(it.group);
                  const t = typeLabel(detail.get(type), type);
                  const summary = (
                    <tr key={it.group} className="r-fold">
                      <td>{words(label)}</td>
                      <td colSpan={5}>
                        <button type="button" className="link-btn" aria-expanded={isOpen} onClick={() => toggle(it.group)}>
                          {it.rels.length} {t}s {isOpen ? '▾' : '▸'}
                        </button>
                      </td>
                    </tr>
                  );
                  return isOpen ? [summary, ...it.rels.map((r) => row(r, true))] : [summary];
                })}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      {unseen.length ? (
        <p className="r-quiet">
          Declared but not seen by any collector: {unseen.map((p, i) => <span key={i}>{i ? ', ' : ''}{p.from.name} {p.rel} {p.to.name}</span>)}.
        </p>
      ) : null}
    </>
  );
}
