// SPDX-License-Identifier: AGPL-3.0-only

// AddRelationship adds intended relationships from a CI, inline on its
// page's Relationships tab: one relationship type (outgoing and incoming
// listed apart), then any number of CIs of the types it allows, searched
// like the CI list. Each chosen CI gets its own edge, with the same edge
// attributes (from the relationship type's own schema). A CI not in the
// list can be created and linked in one go (#/cis/new?from=&link=&dir=).
import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react';
import type { Host } from '../host';
import { scalarText } from '../format';
import { inSentence, resolve, typeLabel, type CIType, type RelType, type Schema } from '../schema';
import type { CI, Rel } from '../ci/model';
import { words } from '../ci/model';
import { SchemaField } from './SchemaField';
import { draftOf, problemsOfError, read, specOf, splitProblems, type Draft, type Spec } from './fields';

const CI_LIMIT = 5000;
const SHOWN = 200;

export interface Choice {
  rt: RelType;
  out: boolean;
  otherTypes: string[];
  single: boolean;
  name: string;
  ends: string;
}

// relChoices lists what a CI can be linked by: each relationship type
// that allows its type at one end, once per direction (out: the CI is the
// from end). An empty end-type list allows any type. single is true when
// the cardinality lets the CI have only one link of the choice.
export function relChoices(ciType: string, relTypes: RelType[]): Choice[] {
  const allows = (list: string[] | undefined, t: string) => !list || list.length === 0 || list.includes(t);
  const out: Choice[] = [];
  for (const rt of [...relTypes].sort((a, b) => a.name.localeCompare(b.name))) {
    const card = rt.cardinality || '';
    if (allows(rt.from_types, ciType)) {
      out.push({ rt, out: true, otherTypes: rt.to_types || [], single: /_to_one$/.test(card), name: rt.name, ends: (rt.to_types || []).join(' / ') || 'any CI' });
    }
    if (allows(rt.to_types, ciType)) {
      out.push({ rt, out: false, otherTypes: rt.from_types || [], single: /^one_to_/.test(card), name: rt.inverse_name || rt.name + ' (inverse)', ends: (rt.from_types || []).join(' / ') || 'any CI' });
    }
  }
  return out;
}

// haystack is the text a CI is searched by: name, owner, tags, type and
// every attribute key and value.
function haystack(c: CI): string {
  const parts: string[] = [c.name, c.owner || '', c.type, ...(c.tags || [])];
  for (const [k, st] of Object.entries(c.attributes || {})) {
    parts.push(k);
    for (const v of [st.intended, st.observed, ...(st.other_sources || [])]) if (v) parts.push(scalarText(v.value));
  }
  return parts.join('\n').toLowerCase();
}

function envOf(c: CI): string {
  const st = c.attributes?.environment;
  const v = st && (st.intended || st.observed);
  return v ? scalarText(v.value) : '';
}

export function AddRelationship({ host, ci, relTypes, rels, types, onAdded, onCancel }: {
  host: Host;
  ci: CI;
  relTypes: RelType[];
  rels: Rel[];
  types: CIType[];
  // Called after every chosen CI was linked; names says which.
  onAdded(message: string): void;
  onCancel(): void;
}) {
  const choices = useMemo(() => relChoices(ci.type, relTypes), [ci.type, relTypes]);
  const [choiceIx, setChoiceIx] = useState(-1);
  const choice = choiceIx >= 0 ? choices[choiceIx] : null;
  const [candidates, setCandidates] = useState<CI[] | null>(null);
  const [loadError, setLoadError] = useState('');
  const [q, setQ] = useState('');
  const [typeFilter, setTypeFilter] = useState('');
  const [chosen, setChosen] = useState<CI[]>([]);
  const [done, setDone] = useState<Set<string>>(new Set()); // linked by this form, after a partial failure
  const [drafts, setDrafts] = useState<Record<string, Draft>>({});
  const [fieldErrors, setFieldErrors] = useState<Map<string, string>>(new Map());
  const [summary, setSummary] = useState<{ title: string; items: string[] } | null>(null);
  const [busy, setBusy] = useState(false);
  const errRef = useRef<HTMLDivElement>(null);
  useEffect(() => { if (summary) errRef.current?.focus(); }, [summary]);

  // Edge attributes, from the relationship type's own schema.
  const attrSpecs = useMemo<Spec[]>(() => {
    if (!choice) return [];
    const s = (choice.rt.attribute_schema && typeof choice.rt.attribute_schema === 'object' ? choice.rt.attribute_schema : {}) as Schema;
    return Object.entries((s.properties as Record<string, unknown>) || {}).sort(([a], [b]) => a.localeCompare(b))
      .map(([k, p]) => specOf(s, k, resolve(s, p), undefined));
  }, [choice]);

  // CIs this one already has an edge of the choice with, by kind.
  const { linked, observedOnly } = useMemo(() => {
    const linked = new Set<string>(done);
    const observed = new Set<string>();
    if (choice) {
      for (const r of rels) {
        if (r.type !== choice.rt.name) continue;
        if (choice.out ? r.from_ci !== ci.id : r.to_ci !== ci.id) continue;
        const other = choice.out ? r.to_ci : r.from_ci;
        if (r.kind === 'intended') linked.add(other); else observed.add(other);
      }
    }
    for (const id of linked) observed.delete(id);
    return { linked, observedOnly: observed };
  }, [choice, rels, ci.id, done]);

  useEffect(() => {
    if (!choice) return;
    let live = true;
    setCandidates(null);
    setLoadError('');
    const lists = choice.otherTypes.length
      ? Promise.all(choice.otherTypes.map((t) => host.api<CI[]>('/cis?' + new URLSearchParams({ type: t, limit: String(CI_LIMIT) }))))
      : host.api<CI[]>('/cis?' + new URLSearchParams({ limit: String(CI_LIMIT) })).then((l) => [l]);
    lists.then((ls) => {
      if (live) setCandidates(ls.flat().filter((x) => x.id !== ci.id && x.status !== 'retired').sort((a, b) => a.name.localeCompare(b.name)));
    }).catch((e) => { if (live) setLoadError((e as Error).message); });
    return () => { live = false; };
  }, [choice, host, ci.id]);

  const hay = useMemo(() => new Map((candidates || []).map((c) => [c.id, haystack(c)])), [candidates]);

  if (!choices.length) return <p className="r-empty">No relationship type allows a {ci.type} at either end.</p>;

  const pick = (i: number) => {
    setChoiceIx(i);
    setChosen([]);
    setQ('');
    setTypeFilter('');
    setSummary(null);
    setFieldErrors(new Map());
    const c = choices[i];
    const s = (c.rt.attribute_schema || {}) as Schema;
    setDrafts(Object.fromEntries(Object.entries((s.properties as Record<string, unknown>) || {}).map(([k, p]) => {
      const sp = specOf(s, k, resolve(s, p), undefined);
      return [k, draftOf(sp, undefined)];
    })));
  };
  const toggle = (c: CI, on: boolean) => {
    if (!choice) return;
    if (on) setChosen((prev) => (choice.single ? [c] : [...prev.filter((x) => x.id !== c.id), c]));
    else setChosen((prev) => prev.filter((x) => x.id !== c.id));
  };

  const words_ = q.trim().toLowerCase().split(/\s+/).filter(Boolean);
  const match = (candidates || []).filter((c) => (!typeFilter || c.type === typeFilter) && words_.every((w) => hay.get(c.id)!.includes(w)));
  const shown = match.slice(0, SHOWN);
  const candTypes = [...new Set((candidates || []).map((x) => x.type))].sort();
  const label = (t: string) => inSentence(typeLabel(types.find((x) => x.name === t), t));

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    if (!choice) return;
    setSummary(null);
    setFieldErrors(new Map());
    const problems: string[] = [];
    if (!chosen.length) problems.push('Choose at least one CI to link to.');
    const attributes: Record<string, unknown> = {};
    for (const sp of attrSpecs) {
      try {
        const v = read(sp, drafts[sp.key]);
        if (v !== undefined) attributes[sp.key] = v;
      } catch (e) {
        problems.push(sp.key + ': ' + (e as Error).message);
      }
    }
    const showProblems = (title: string, list: string[]) => {
      const { general, byKey } = splitProblems(list, new Set(attrSpecs.map((s) => s.key)));
      setFieldErrors(new Map([...byKey].map(([k, v]) => [k, v.join('; ')])));
      setSummary({ title, items: [...general, ...[...byKey].map(([k, v]) => k + ': ' + v.join('; '))] });
    };
    if (problems.length) { showProblems('Fix these before adding:', problems); return; }
    setBusy(true);
    const added: CI[] = [];
    const failed: string[] = [];
    // One POST per CI, in order, so a failure names its CI and the rest
    // still go in.
    for (const t of chosen) {
      const body: Record<string, unknown> = {
        type: choice.rt.name, kind: 'intended', source: 'ui',
        from_ci: choice.out ? ci.id : t.id,
        to_ci: choice.out ? t.id : ci.id,
      };
      if (Object.keys(attributes).length) body.attributes = attributes;
      try {
        await host.api('/relationships', { method: 'POST', body });
        added.push(t);
      } catch (e) {
        failed.push(t.name + ': ' + problemsOfError(e).join('; '));
      }
    }
    setBusy(false);
    const names = added.map((t) => t.name).join(', ');
    if (!failed.length) {
      onAdded('Added ' + words(choice.name) + ' ' + names + '.');
      return;
    }
    if (added.length) host.changed();
    setDone((prev) => new Set([...prev, ...added.map((t) => t.id)]));
    setChosen((prev) => prev.filter((x) => !added.some((a) => a.id === x.id)));
    // A schema error names an edge attribute: show it on its field too.
    showProblems((added.length ? 'Added ' + names + '. ' : '') + 'Not added:', failed.flatMap((m) => {
      const detail = m.slice(m.indexOf(': ') + 2);
      return attrSpecs.some((s) => detail.startsWith(s.key + ': ')) ? [m, detail] : [m];
    }));
  };

  const group = (out: boolean) => {
    const list = choices.map((c, i) => [c, i] as const).filter(([c]) => c.out === out);
    if (!list.length) return null;
    return (
      <div className="r-rel-choices">
        <div className="r-sub">{out ? ci.name + ' →' : '→ ' + ci.name}</div>
        <div className="rel-choices">
          {list.map(([c, i]) => (
            <label key={i} className={'rel-choice' + (i === choiceIx ? ' is-picked' : '')} title={c.rt.description || ''}>
              <input type="radio" name="rel-type" checked={i === choiceIx} onChange={() => pick(i)} />
              <span>{words(c.name)}</span>
              <span className="sub">{c.ends}</span>
            </label>
          ))}
        </div>
      </div>
    );
  };

  const n = chosen.length;
  return (
    <form className="r-form r-relform" noValidate onSubmit={submit} aria-label="Add a relationship">
      {summary ? (
        <div className="error-box" role="alert" tabIndex={-1} ref={errRef}>
          <strong>{summary.title}</strong>
          <ul>{summary.items.map((p, i) => <li key={i}>{p}</li>)}</ul>
        </div>
      ) : null}
      <fieldset className="rel-type-field">
        <legend>Relationship</legend>
        {group(true)}
        {group(false)}
      </fieldset>
      {choice ? (
        <div className="field form-field wide rel-target-field">
          <label htmlFor="rel-search">Related CIs</label>
          <div className="rel-search-row">
            <input
              id="rel-search"
              type="search"
              placeholder="Search name, address, tag…"
              autoComplete="off"
              value={q}
              disabled={!candidates}
              onChange={(e) => setQ(e.target.value)}
              onKeyDown={(e) => { if (e.key === 'Enter') e.preventDefault(); }}
              aria-describedby="rel-target-help"
            />
            {candTypes.length > 1 ? (
              <select aria-label="CI type" value={typeFilter} onChange={(e) => setTypeFilter(e.target.value)}>
                <option value="">All types</option>
                {candTypes.map((t) => <option key={t} value={t}>{t}</option>)}
              </select>
            ) : null}
          </div>
          {n ? (
            <ul className="chips rel-picked" aria-label="Chosen CIs">
              {chosen.map((c) => (
                <li key={c.id} className="rel-picked-item">
                  {c.name}
                  <button type="button" className="chip-x" aria-label={'Remove ' + c.name} onClick={() => toggle(c, false)}>×</button>
                </li>
              ))}
            </ul>
          ) : null}
          {candidates && candidates.length ? (
            <ul className="rel-targets">
              {shown.map((c) => {
                const isLinked = linked.has(c.id);
                const on = chosen.some((x) => x.id === c.id);
                return (
                  <li key={c.id} className={isLinked ? 'is-linked' : on ? 'is-picked' : ''}>
                    <label>
                      <input
                        type={choice.single ? 'radio' : 'checkbox'}
                        name="rel-target"
                        checked={on || isLinked}
                        disabled={isLinked}
                        onChange={(e) => toggle(c, e.target.checked)}
                      />
                      <span className="rel-target-name">{c.name}</span>
                      <span className="sub">
                        {[c.type, c.status, envOf(c)].filter(Boolean).join(' · ')}
                        {isLinked ? ' · already linked' : observedOnly.has(c.id) ? ' · observed, not declared' : ''}
                      </span>
                    </label>
                  </li>
                );
              })}
            </ul>
          ) : null}
          <div id="rel-target-help" className="help">
            {loadError ? 'Could not load CIs: ' + loadError
              : !candidates ? 'Loading CIs…'
              : !candidates.length ? 'No CI of ' + (choice.otherTypes.join(' / ') || 'any type') + ' to link to.'
              : (match.length > shown.length ? 'Showing ' + shown.length + ' of ' + match.length + '; search to narrow.' : match.length + ' of ' + candidates.length + ' CIs.')
                + (choice.single ? ' ' + ci.name + ' can have only one ' + words(choice.name) + ' link.' : '')}
          </div>
          {choice.otherTypes.length ? (
            <div className="help">
              Not in the list?{' '}
              {choice.otherTypes.map((t, i) => (
                <span key={t}>
                  {i ? ' · ' : ''}
                  <a href={'#/cis/new?' + new URLSearchParams({ type: t, from: ci.id, link: choice.rt.name, dir: choice.out ? 'out' : 'in' })}>New {label(t)} and link it</a>
                </span>
              ))}
            </div>
          ) : null}
        </div>
      ) : null}
      {attrSpecs.length ? (
        <div className="form-grid">
          {attrSpecs.map((sp) => (
            <SchemaField
              key={choiceIx + ':' + sp.key}
              spec={sp}
              draft={drafts[sp.key] ?? ''}
              onChange={(d) => { setDrafts((p) => ({ ...p, [sp.key]: d })); setFieldErrors((m) => { const x = new Map(m); x.delete(sp.key); return x; }); }}
              error={fieldErrors.get(sp.key)}
            />
          ))}
        </div>
      ) : null}
      <div className="form-actions">
        <button type="submit" className="btn btn-primary" disabled={!choice || !n || busy}>
          {busy ? 'Adding…' : n > 1 ? 'Add ' + n + ' relationships' : 'Add relationship'}
        </button>
        <button type="button" className="btn" onClick={onCancel}>Cancel</button>
        <span className="r-sub">Added as intended. Observed relationships come from collectors.</span>
      </div>
    </form>
  );
}
