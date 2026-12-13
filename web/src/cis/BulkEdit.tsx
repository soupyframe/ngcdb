// SPDX-License-Identifier: AGPL-3.0-only

// Bulk edit on the CI list: what will change on the selected CIs, before
// it does? Set or clear the owner, add or remove tags, and set intended
// attribute values (any attribute every selected type has and lets be
// intended, scalars and lists of scalars: environment and role among
// them), with a preview of each CI's change. Apply sends one PATCH
// /api/cis, which writes all or nothing, each CI's change in its history.
import { useMemo, useState, type ReactNode } from 'react';
import type { Host } from '../host';
import { scalarText } from '../format';
import { itemsOf, keyLabel, kindsOf, labelOf, propsOf, type CIType, type Schema } from '../schema';
import { problemsOfError } from '../ciform/fields';
import type { CI } from '../ci/model';

// An attribute edit: set a scalar, or add or remove a list element.
export interface AttrEdit { key: string; op: 'set' | 'add' | 'remove'; value: string }

export interface BulkForm {
  owner: string | null; // null: leave it
  addTags: string[];
  removeTags: string[];
  attrs: AttrEdit[];
}

export interface Planned {
  ci: CI;
  owner?: string;
  tags?: string[];
  intended: Record<string, unknown>;
  diff: { field: string; old: unknown; new: unknown }[];
}

const isScalarSchema = (p: Schema | undefined) => !!p && (['string', 'integer', 'number', 'boolean'].includes(p.type as string) || Array.isArray(p.enum));
const isListSchema = (p: Schema | undefined) => !!p && p.type === 'array' && isScalarSchema(itemsOf(p));

// editableKeys are the attributes a bulk edit offers: every selected
// type has them, intended values are allowed, and they are a scalar or a
// list of scalars.
export function editableKeys(cis: CI[], typeByName: Map<string, CIType>): string[] {
  const types = [...new Set(cis.map((c) => c.type))].map((t) => propsOf(typeByName.get(t)));
  if (!types.length) return [];
  return Object.keys(types[0]).filter((k) => types.every((ps) => {
    const p = ps[k];
    return p && kindsOf(p).includes('intended') && (isScalarSchema(p) || isListSchema(p));
  })).sort();
}

// typed turns the text of a field into the value its schema wants.
export function typed(p: Schema | undefined, text: string): unknown {
  const t = p?.type;
  if (t === 'integer' || t === 'number') return text.trim() === '' ? text : Number(text);
  if (t === 'boolean') return text === 'true';
  return text;
}

const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);

// plan works out each CI's change; a CI the form doesn't change is left
// out of the result.
export function plan(cis: CI[], f: BulkForm, typeByName: Map<string, CIType>): Planned[] {
  const out: Planned[] = [];
  for (const ci of cis) {
    const p: Planned = { ci, intended: {}, diff: [] };
    if (f.owner !== null && f.owner.trim() !== (ci.owner || '')) {
      p.owner = f.owner.trim();
      p.diff.push({ field: 'owner', old: ci.owner || '', new: p.owner });
    }
    const cur = ci.tags || [];
    const tags = [...cur.filter((t) => !f.removeTags.includes(t)), ...f.addTags.filter((t) => !cur.includes(t) && !f.removeTags.includes(t))];
    if (!same(tags, cur)) {
      p.tags = tags;
      p.diff.push({ field: 'tags', old: cur, new: tags });
    }
    const props = propsOf(typeByName.get(ci.type));
    for (const e of f.attrs) {
      if (!e.key || e.value === '') continue;
      const prop = props[e.key];
      const old = p.intended[e.key] !== undefined ? p.intended[e.key] : ci.attributes?.[e.key]?.intended?.value;
      let next: unknown;
      if (e.op === 'set') next = typed(prop, e.value);
      else {
        if (e.op === 'remove' && !Array.isArray(old)) continue; // nothing to remove
        const list = Array.isArray(old) ? old : [];
        const v = typed(itemsOf(prop), e.value);
        next = e.op === 'add' ? (list.some((x) => same(x, v)) ? list : [...list, v]) : list.filter((x) => !same(x, v));
      }
      if (same(next, old)) continue;
      p.intended[e.key] = next;
      const at = p.diff.findIndex((d) => d.field === e.key);
      if (at >= 0) p.diff[at].new = next;
      else p.diff.push({ field: e.key, old: old === undefined ? null : old, new: next });
    }
    if (p.diff.length) out.push(p);
  }
  return out;
}

// shown is a value as the preview shows it: enum values by their label.
function shown(p: Schema | undefined, v: unknown): string {
  const one = (q: Schema | undefined, x: unknown) => labelOf(q, x) || scalarText(x);
  if (Array.isArray(v)) return v.map((x) => one(itemsOf(p), x)).join(', ');
  return one(p, v);
}

const cap = (s: string) => s.replace(/^./, (c) => c.toUpperCase());

function splitTags(s: string): string[] {
  return [...new Set(s.split(/[,\s]+/).map((t) => t.trim()).filter(Boolean))];
}

export function BulkEdit({ host, cis, typeByName, done, cancel }: {
  host: Host;
  cis: CI[];
  typeByName: Map<string, CIType>;
  done(n: number): void;
  cancel(): void;
}) {
  const [ownerOn, setOwnerOn] = useState(false);
  const [owner, setOwner] = useState('');
  const [addTags, setAddTags] = useState('');
  const [removeTags, setRemoveTags] = useState<string[]>([]);
  const [attrs, setAttrs] = useState<AttrEdit[]>([{ key: '', op: 'set', value: '' }]);
  const [busy, setBusy] = useState(false);
  const [problems, setProblems] = useState<string[]>([]);

  const keys = useMemo(() => editableKeys(cis, typeByName), [cis, typeByName]);
  const anyProps = useMemo(() => propsOf(typeByName.get(cis[0]?.type || '')), [cis, typeByName]);
  const presentTags = useMemo(() => [...new Set(cis.flatMap((c) => c.tags || []))].sort(), [cis]);
  const form: BulkForm = { owner: ownerOn ? owner : null, addTags: splitTags(addTags), removeTags, attrs };
  const planned = plan(cis, form, typeByName);

  const setAttr = (i: number, patch: Partial<AttrEdit>) => setAttrs((as) => as.map((a, j) => (j === i ? { ...a, ...patch } : a)));

  const apply = async () => {
    setBusy(true);
    setProblems([]);
    const changes = planned.map((p) => ({
      id: p.ci.id,
      ...(p.owner !== undefined ? { owner: p.owner } : {}),
      ...(p.tags !== undefined ? { tags: p.tags } : {}),
      ...(Object.keys(p.intended).length ? { intended: p.intended } : {}),
    }));
    try {
      await host.api('/cis', { method: 'PATCH', body: { source: 'ui', changes } });
      done(changes.length);
    } catch (e) {
      setBusy(false);
      setProblems(problemsOfError(e));
    }
  };

  const valueField = (e: AttrEdit, i: number): ReactNode => {
    const p = anyProps[e.key];
    const scalar = e.op === 'set' ? p : itemsOf(p);
    const id = 'bulk-v-' + i;
    const label = <label htmlFor={id} className="visually-hidden">Value</label>;
    const opts = Array.isArray(scalar?.enum) ? (scalar!.enum as unknown[]) : scalar?.type === 'boolean' ? [true, false] : null;
    if (opts) {
      return (
        <>{label}
          <select id={id} value={e.value} onChange={(ev) => setAttr(i, { value: ev.target.value })}>
            <option value="">value…</option>
            {opts.map((o) => <option key={String(o)} value={String(o)}>{labelOf(scalar, o) || (typeof o === 'boolean' ? (o ? 'yes' : 'no') : String(o))}</option>)}
          </select>
        </>
      );
    }
    const num = scalar?.type === 'integer' || scalar?.type === 'number';
    return <>{label}<input id={id} type={num ? 'number' : 'text'} value={e.value} onChange={(ev) => setAttr(i, { value: ev.target.value })} /></>;
  };

  return (
    <section className="r-card r-bulk" aria-labelledby="bulk-h">
      <h2 id="bulk-h">Edit {cis.length} {cis.length === 1 ? 'CI' : 'CIs'}</h2>
      {problems.length ? (
        <div className="error-box" role="alert"><strong>Nothing was changed:</strong><ul>{problems.map((p, i) => <li key={i}>{p}</li>)}</ul></div>
      ) : null}
      <div className="r-bulk-grid">
        <div className="field">
          <label className="check"><input type="checkbox" checked={ownerOn} onChange={(e) => setOwnerOn(e.target.checked)} /> Set the owner</label>
          {ownerOn ? <input aria-label="Owner" placeholder="empty clears it" value={owner} onChange={(e) => setOwner(e.target.value)} /> : null}
        </div>
        <div className="field">
          <label htmlFor="bulk-add-tags">Add tags</label>
          <input id="bulk-add-tags" placeholder="pci, backup" value={addTags} onChange={(e) => setAddTags(e.target.value)} />
        </div>
        {presentTags.length ? (
          <fieldset className="field">
            <legend>Remove tags</legend>
            {presentTags.map((t) => (
              <label key={t} className="check">
                <input type="checkbox" checked={removeTags.includes(t)}
                  onChange={(e) => setRemoveTags((r) => (e.target.checked ? [...r, t] : r.filter((x) => x !== t)))} /> {t}
              </label>
            ))}
          </fieldset>
        ) : null}
      </div>
      {keys.length ? (
        <fieldset className="r-bulk-attrs">
          <legend>Intended values</legend>
          {attrs.map((e, i) => {
            const list = isListSchema(anyProps[e.key]);
            return (
              <div key={i} className="r-bulk-attr">
                <label htmlFor={'bulk-k-' + i} className="visually-hidden">Attribute</label>
                <select id={'bulk-k-' + i} value={e.key} onChange={(ev) => setAttr(i, { key: ev.target.value, op: isListSchema(anyProps[ev.target.value]) ? 'add' : 'set', value: '' })}>
                  <option value="">attribute…</option>
                  {keys.map((k) => <option key={k} value={k}>{cap(keyLabel(k, anyProps[k]))}</option>)}
                </select>
                {e.key ? (
                  <>
                    <label htmlFor={'bulk-op-' + i} className="visually-hidden">Change</label>
                    {list ? (
                      <select id={'bulk-op-' + i} value={e.op} onChange={(ev) => setAttr(i, { op: ev.target.value as AttrEdit['op'] })}>
                        <option value="add">add</option>
                        <option value="remove">remove</option>
                      </select>
                    ) : <span className="muted">set to</span>}
                    {valueField(e, i)}
                  </>
                ) : null}
                {attrs.length > 1 ? <button type="button" className="link-btn" onClick={() => setAttrs((as) => as.filter((_, j) => j !== i))}>Remove</button> : null}
              </div>
            );
          })}
          <button type="button" className="link-btn" onClick={() => setAttrs((as) => [...as, { key: '', op: 'set', value: '' }])}>Another attribute</button>
        </fieldset>
      ) : null}
      <h3 className="r-pv-h">Preview</h3>
      {planned.length ? (
        <>
          <p className="muted">
            {planned.length === cis.length
              ? planned.length + (planned.length === 1 ? ' CI changes.' : ' CIs change.')
              : planned.length + ' of ' + cis.length + ' CIs change; the others already match.'}
          </p>
          <div className="table-wrap r-bulk-preview">
            <table className="r-table">
              <thead><tr><th scope="col">CI</th><th scope="col">Field</th><th scope="col">Now</th><th scope="col">After</th></tr></thead>
              <tbody>
                {planned.flatMap((p) => p.diff.map((d, j) => (
                  <tr key={p.ci.id + d.field}>
                    {j === 0 ? <td rowSpan={p.diff.length}>{p.ci.name}</td> : null}
                    <td>{d.field === 'owner' || d.field === 'tags' ? cap(d.field) : cap(keyLabel(d.field, propsOf(typeByName.get(p.ci.type))[d.field]))}</td>
                    <td>{shown(propsOf(typeByName.get(p.ci.type))[d.field], d.old) || <span className="muted">none</span>}</td>
                    <td>{shown(propsOf(typeByName.get(p.ci.type))[d.field], d.new) || <span className="muted">none</span>}</td>
                  </tr>
                )))}
              </tbody>
            </table>
          </div>
        </>
      ) : <p className="muted">Nothing would change yet.</p>}
      <div className="form-actions">
        <button type="button" className="btn btn-primary" disabled={busy || !planned.length} onClick={apply}>
          {busy ? 'Applying…' : planned.length ? 'Apply to ' + planned.length + (planned.length === 1 ? ' CI' : ' CIs') : 'Apply'}
        </button>
        <button type="button" className="btn" onClick={cancel}>Cancel</button>
      </div>
    </section>
  );
}
