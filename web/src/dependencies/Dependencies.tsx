// SPDX-License-Identifier: AGPL-3.0-only

// Undeclared dependencies (#/dependencies?ci=&view=&sel=): what depends on
// what, as the roll-up rules read it from observed traffic or a collector
// reports it directly, that no intended edge declares yet. Edges from a
// source the relationship type's declared_by lists (one that reads them
// from configuration) count as declared, so the server leaves them out. Each pair shows the chain of edges that
// implies it. Declare it (an intended edge, with its impact where the
// relationship type lets one edge set it), or dismiss it as not a
// dependency to declare (several at once, ticked in the list). Dismissed
// pairs are listed apart and can be proposed again; "Declared, not seen"
// lists the intended edges nothing confirms. Nothing here knows a CI or
// relationship type: the rules are the server's data (rollups).
import { useCallback, useEffect, useState } from 'react';
import { Explorer, type Column } from '../Explorer';
import { Segmented, Time, actorText } from '../format';
import { replaceParams, type Host } from '../host';
import { impactModeKey, labelOf, type RelType } from '../schema';
import { Card, ErrorBox, Head } from '../ui/parts';
import { useNames } from '../ipam/parts';
import { words } from '../ci/model';
import { UI_SOURCE } from '../ciform/CIForm';
import type { Dismissal } from '../proposals/model';
import {
  QUEUE, dismissedRows, foundBy, leftover, parseKey, undeclaredRows, unmatchedRows, unseenRows,
  type DismissedRow, type Drift, type Hop, type Row, type Unmatched, type UnseenRow,
} from './model';

export const DEPENDENCIES_SUB = 'Dependencies collectors observe or traffic implies that no intended relationship declares';

type View = 'open' | 'unseen' | 'dismissed';
const VIEWS: [View, string][] = [['open', 'Undeclared'], ['unseen', 'Declared, not seen'], ['dismissed', 'Dismissed']];

const pairText = (r: { relationship: string; from: { name: string }; to: { name: string } }) =>
  r.from.name + ' ' + words(r.relationship) + ' ' + r.to.name;

export function Dependencies({ host }: { host: Host }) {
  const ci = host.query.get('ci') || '';
  const asked = host.query.get('view');
  const [view, setView] = useState<View>(asked === 'unseen' || asked === 'dismissed' ? asked : 'open');
  const [drift, setDrift] = useState<Drift | null>(null);
  const [relTypes, setRelTypes] = useState<Map<string, RelType>>(new Map());
  const [dismissals, setDismissals] = useState<Dismissal[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [notice, setNotice] = useState('');
  const [ciName, setCIName] = useState('');
  // After an action the list is read again and the first row shown: the
  // chosen one may be gone.
  const [round, setRound] = useState(0);
  const [ticked, setTicked] = useState<Set<string>>(new Set());
  const names = useNames(host);

  const load = useCallback(() => {
    setError(null);
    host.api<Drift>('/edge-drift' + (ci ? '?ci=' + encodeURIComponent(ci) : '')).then(setDrift, setError);
    host.api<Dismissal[]>('/dismissals?queue=' + QUEUE).then((d) => setDismissals(d || []), setError);
  }, [host, ci]);
  useEffect(() => { document.title = 'Undeclared dependencies · ngcdb'; load(); }, [load]);
  useEffect(() => {
    host.api<RelType[]>('/relationship-types').then((ts) => setRelTypes(new Map((ts || []).map((t) => [t.name, t]))), () => {});
  }, [host]);
  useEffect(() => {
    if (ci) host.api<{ name: string }>('/cis/' + ci).then((c) => setCIName(c.name), () => setCIName(''));
  }, [host, ci]);

  const rows = undeclaredRows(drift);
  const choose = (v: View) => {
    setView(v);
    setTicked(new Set());
    replaceParams({ view: v === 'open' ? '' : v, sel: '' });
  };
  const done = (msg: string) => {
    setNotice(msg);
    replaceParams({ sel: '' });
    setRound((n) => n + 1);
    setTicked(new Set());
    host.changed();
    load();
  };
  const fail = (e: unknown) => setError(e);

  const declareOne = (r: Row, mode: string) => {
    const key = impactModeKey(relTypes.get(r.relationship));
    return host.api('/relationships', { method: 'POST', body: {
      type: r.relationship, from_ci: r.from.id, to_ci: r.to.id, kind: 'intended', source: UI_SOURCE,
      ...(key && mode ? { attributes: { [key]: mode } } : {}),
    } });
  };
  const dismissOne = (r: Row, note?: string) =>
    host.api('/dismissals', { method: 'POST', body: { queue: QUEUE, key: r.key, ci_id: r.from.id, note: note || undefined, source: UI_SOURCE } });

  const declare = async (r: Row, mode: string) => {
    try {
      await declareOne(r, mode);
      done('Declared: ' + pairText(r) + '.');
    } catch (e) { fail(e); }
  };
  const dismiss = async (r: Row, note: string) => {
    if (!(await host.ask({
      title: 'Not a dependency to declare?',
      body: pairText(r) + ' is no longer proposed, even while traffic still implies it. Dismissed lists it, where you can propose it again.',
      confirmLabel: 'Dismiss',
    }))) return;
    try {
      await dismissOne(r, note);
      done('Dismissed: ' + pairText(r) + '.');
    } catch (e) { fail(e); }
  };
  const bulk = async (what: 'declare' | 'dismiss') => {
    const list = rows.filter((r) => ticked.has(r.key));
    if (!list.length) return;
    const n0 = list.length + ' dependenc' + (list.length === 1 ? 'y' : 'ies');
    if (!(await host.ask(what === 'declare'
      ? { title: 'Declare ' + n0 + '?', body: 'Each becomes an intended relationship with its type\'s default impact. ' + list.map(pairText).join('; ') + '.', confirmLabel: 'Declare' }
      : { title: 'Dismiss ' + n0 + '?', body: 'They are no longer proposed; Dismissed lists them, where you can propose them again. ' + list.map(pairText).join('; ') + '.', confirmLabel: 'Dismiss' }))) return;
    const failed: string[] = [];
    for (const r of list) {
      try {
        if (what === 'declare') await declareOne(r, '');
        else await dismissOne(r);
      } catch (e) { failed.push(pairText(r) + ' (' + (e as Error).message + ')'); }
    }
    const n = list.length - failed.length;
    const verb = what === 'declare' ? 'Declared' : 'Dismissed';
    done((n ? verb + ' ' + n + ' dependenc' + (n === 1 ? 'y' : 'ies') + '.' : '') + (failed.length ? ' Not ' + verb.toLowerCase() + ': ' + failed.join(', ') + '.' : ''));
  };
  const undo = async (d: Dismissal, what: string) => {
    try {
      await host.api('/dismissals/' + d.id + '?source=' + UI_SOURCE, { method: 'DELETE' });
      done(what);
    } catch (e) { fail(e); }
  };
  // Removing an unseen declaration removes every intended edge of that type
  // between the two (one per source that declared it).
  const removeDeclared = async (u: UnseenRow) => {
    if (!(await host.ask({
      title: 'Remove this declared dependency?',
      body: 'The intended relationship ' + pairText(u) + '. No collector confirms it; the change log keeps a record of it.',
      confirmLabel: 'Remove',
      danger: true,
    }))) return;
    try {
      const rels = await host.api<{ id: string; to_ci: string; from_ci: string }[]>('/relationships?ci=' + u.from.id
        + '&type=' + encodeURIComponent(u.relationship) + '&kind=intended');
      const mine = (rels || []).filter((r) => r.from_ci === u.from.id && r.to_ci === u.to.id);
      for (const r of mine) await host.api('/relationships/' + r.id + '?source=' + UI_SOURCE, { method: 'DELETE' });
      done('Removed: ' + pairText(u) + '.');
    } catch (e) { fail(e); }
  };

  const tick = (keys: string[], on: boolean) => setTicked((s) => {
    const n = new Set(s);
    for (const k of keys) { if (on) n.add(k); else n.delete(k); }
    return n;
  });
  const columns: Column<Row>[] = [
    { label: 'From', cell: (r) => <>{r.from.name} <span className="r-sub">{r.from.type}</span></> },
    { label: 'Relationship', cell: (r) => <span className="mono">{r.relationship}</span> },
    { label: 'To', cell: (r) => <>{r.to.name} <span className="r-sub">{r.to.type}</span></> },
    { label: 'Found by', cell: (r) => r.rules.map((x) => x === 'observed' && r.sources?.length ? r.sources.join(', ') : x).join(', ') + (r.guessed ? ' (a guess)' : '') },
  ];

  const unseen = unseenRows(drift);
  const dismissed = dismissedRows(drift);
  const gone = dismissals ? leftover(dismissals, drift).filter((d) => !ci || d.key.includes(ci)) : null;
  const warnings = (drift?.relationships || []).flatMap((s) => s.warnings.map((w) => s.relationship + ': ' + w));

  return (
    <div className="r-page r-dependencies">
      <Head
        title={ci && ciName ? 'Undeclared dependencies of ' + ciName : 'Undeclared dependencies'}
        sub={<>{DEPENDENCIES_SUB}{ci ? <> · <a href="#/dependencies">all CIs</a></> : null}</>}
      />
      <Segmented legend="Show" name="dependency-view" options={VIEWS} value={view} onChange={choose} />
      {notice ? <p className="r-notice" role="status">{notice}</p> : null}
      {error ? <ErrorBox error={error} /> : null}
      {warnings.length ? <p className="r-quiet">Roll-up rules to check: {warnings.join('; ')}.</p> : null}
      {!drift ? (
        <p className="loading" role="status">Loading dependencies…</p>
      ) : view === 'dismissed' ? (
        <Dismissed rows={dismissed} gone={gone} names={names} undo={undo} />
      ) : view === 'unseen' ? (
        <>
          <Unseen rows={unseen} remove={removeDeclared} />
          <UnmatchedEdges rows={unmatchedRows(drift)} />
        </>
      ) : rows.length === 0 ? (
        <p className="r-empty">
          Nothing undeclared: every dependency the roll-up rules find is declared{dismissed.length ? ' or dismissed' : ''}.
          {' '}They read what agents and collectors observe (a host connecting to another's port), so pairs appear as hosts report traffic.
        </p>
      ) : (
        <>
          {ticked.size ? (
            <div className="r-tick-bar">
              <span className="r-sub">{ticked.size} selected</span>
              <button type="button" className="btn btn-small" onClick={() => bulk('declare')}>Declare {ticked.size}</button>
              <button type="button" className="btn btn-small" onClick={() => bulk('dismiss')}>Dismiss {ticked.size}</button>
              <button type="button" className="link-btn" onClick={() => setTicked(new Set())}>Clear</button>
            </div>
          ) : null}
          <Explorer
            key={round}
            host={host}
            caption="Undeclared dependencies"
            rows={rows}
            columns={columns}
            rowKey={(r) => r.key}
            rowLabel={(r) => pairText(r)}
            selection={ticked}
            onSelect={tick}
            preview={(r) => <Preview r={r} rt={relTypes.get(r.relationship)} declare={declare} dismiss={dismiss} />}
            selected={round ? '' : host.query.get('sel') || ''}
          />
        </>
      )}
    </div>
  );
}

function Preview({ r, rt, declare, dismiss }: {
  r: Row;
  rt: RelType | undefined;
  declare(r: Row, mode: string): void;
  dismiss(r: Row, note: string): void;
}) {
  const key = impactModeKey(rt);
  const prop = key ? rt?.attribute_schema?.properties?.[key] : undefined;
  const name = (v: string) => labelOf(prop, v) || words(v);
  const [mode, setMode] = useState('');
  const [note, setNote] = useState('');
  const def = rt?.impact?.mode;
  return (
    <div className="r-pv" key={r.key}>
      <h2 className="r-pv-name">
        <a href={'#/cis/' + r.from.id}>{r.from.name}</a> <span className="mono r-sub">{r.relationship}</span> <a href={'#/cis/' + r.to.id}>{r.to.name}</a>
      </h2>
      {prop && Array.isArray(prop.enum) ? (
        <div className="field form-field">
          <label htmlFor="dep-impact">Impact if declared</label>
          <select id="dep-impact" value={mode} onChange={(e) => setMode(e.target.value)}>
            <option value="">Default{def ? ': ' + name(def) : ''}</option>
            {(prop.enum as string[]).map((v) => <option key={v} value={v}>{name(v)}</option>)}
          </select>
        </div>
      ) : null}
      <div className="r-pv-actions">
        <button type="button" className="btn btn-primary btn-small" onClick={() => declare(r, mode)}>Declare</button>
        <button type="button" className="btn btn-small btn-quiet" onClick={() => dismiss(r, note)}>Not a dependency</button>
      </div>
      <div className="field form-field">
        <label htmlFor="dep-note">Note if dismissed <span className="r-sub">optional</span></label>
        <input id="dep-note" type="text" autoComplete="off" value={note} placeholder="Why, for whoever reads Dismissed"
          onChange={(e) => setNote(e.target.value)} />
      </div>
      <h3 className="r-pv-h">Why it is proposed</h3>
      <p className="r-quiet">{capital(foundBy(r).join(' and '))}, through:</p>
      <Evidence path={r.path} />
      {r.guessed ? (
        <p className="r-quiet">
          A guess: nothing reported says which component on the way made the connection, so every one there is proposed.
        </p>
      ) : r.matched?.length ? (
        <p className="r-quiet">Attributed by <span className="mono">{r.matched.join(', ')}</span>, which made the connection.</p>
      ) : null}
    </div>
  );
}

const capital = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

// Evidence is the chain of edges that implies a pair, one hop per line.
export function Evidence({ path }: { path: Hop[] }) {
  return (
    <ol className="r-list r-evidence">
      {path.map((h, i) => (
        <li key={i} className="r-row">
          <a href={'#/cis/' + h.from.id}>{h.from.name}</a>
          <span className="mono r-sub">{h.relationship}</span>
          <a href={'#/cis/' + h.to.id}>{h.to.name}</a>
          <span className="r-sub">{h.to.type}</span>
        </li>
      ))}
    </ol>
  );
}

function Unseen({ rows, remove }: { rows: UnseenRow[]; remove(u: UnseenRow): void }) {
  if (!rows.length) return <p className="r-empty">Every declared dependency the roll-up rules cover is confirmed by observed traffic.</p>;
  return (
    <>
      <p className="r-quiet">
        Declared, between types a roll-up rule covers, but nothing observed confirms them: out of date, or traffic no collector reports
        (a host without the agent, a managed service).
      </p>
      <table className="r-table">
        <caption className="visually-hidden">Declared dependencies not seen</caption>
        <thead><tr><th scope="col">From</th><th scope="col">Relationship</th><th scope="col">To</th><th scope="col"><span className="visually-hidden">Actions</span></th></tr></thead>
        <tbody>
          {rows.map((u) => (
            <tr key={u.key}>
              <td><a href={'#/cis/' + u.from.id + '?at=relationships'}>{u.from.name}</a> <span className="r-sub">{u.from.type}</span></td>
              <td className="mono">{u.relationship}</td>
              <td><a href={'#/cis/' + u.to.id}>{u.to.name}</a> <span className="r-sub">{u.to.type}</span></td>
              <td><button type="button" className="link-btn" onClick={() => remove(u)}>Remove</button></td>
            </tr>
          ))}
        </tbody>
      </table>
    </>
  );
}

// UnmatchedEdges lists connections no component claims: a declared
// dependency may be unseen only because its component doesn't list the
// process that connects.
function UnmatchedEdges({ rows }: { rows: Unmatched[] }) {
  if (!rows.length) return null;
  return (
    <Card title="Connections no component claims" count={rows.length}>
      <p className="r-quiet">
        Seen, but made by something no component on the host is named like or lists, so they confirm nothing.
        If one belongs to a component, add the name to it.
      </p>
      <ul className="r-list">
        {rows.map((u) => (
          <li key={u.from.id + u.to.id} className="r-row">
            <a href={'#/cis/' + u.from.id}>{u.from.name}</a>
            <span className="r-sub">to</span>
            <a href={'#/cis/' + u.to.id}>{u.to.name}</a>
            <span className="r-sub">{words(u.attribute)}</span>
            <span className="mono">{u.values.join(', ')}</span>
          </li>
        ))}
      </ul>
    </Card>
  );
}

function Dismissed({ rows, gone, names, undo }: {
  rows: DismissedRow[];
  gone: Dismissal[] | null;
  names: Map<string, { name: string }> | null;
  undo(d: Dismissal, msg: string): void;
}) {
  if (!rows.length && !gone?.length) return <p className="r-empty">Nothing dismissed.</p>;
  const name = (id: string) => names?.get(id)?.name || 'a CI';
  return (
    <>
      {rows.length ? (
        <table className="r-table">
          <caption className="visually-hidden">Dismissed dependencies</caption>
          <thead><tr><th scope="col">Dependency</th><th scope="col">By</th><th scope="col">When</th><th scope="col"><span className="visually-hidden">Actions</span></th></tr></thead>
          <tbody>
            {rows.map((r) => (
              <tr key={r.key}>
                <td>
                  <a href={'#/cis/' + r.from.id}>{r.from.name}</a> <span className="mono r-sub">{r.relationship}</span> <a href={'#/cis/' + r.to.id}>{r.to.name}</a>
                  {r.dismissal.note ? <div className="r-sub">{r.dismissal.note}</div> : null}
                </td>
                <td>{actorText(r.dismissal.actor)}</td>
                <td><Time iso={r.dismissal.created_at} rel /></td>
                <td><button type="button" className="link-btn" onClick={() => undo(r.dismissal, 'Proposed again: ' + pairText(r) + '.')}>Propose again</button></td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : null}
      {gone?.length ? (
        <Card title="No longer seen" count={gone.length}>
          <p className="r-quiet">Dismissed pairs the rules don't find now. They stay dismissed if the traffic comes back.</p>
          <ul className="r-list">
            {gone.map((d) => {
              const k = parseKey(d.key);
              const text = k ? name(k.from) + ' ' + words(k.relationship) + ' ' + name(k.to) : d.key;
              return (
                <li key={d.id} className="r-row">
                  <span>{text}</span>
                  {d.note ? <span className="r-sub">{d.note}</span> : null}
                  <button type="button" className="link-btn" onClick={() => undo(d, 'Forgot the dismissal of ' + text + '.')}>Forget</button>
                </li>
              );
            })}
          </ul>
        </Card>
      ) : null}
    </>
  );
}
