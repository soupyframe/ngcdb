// SPDX-License-Identifier: AGPL-3.0-only

// The policy editor's condition lists (which CIs it covers, what each must
// have). A row picks an attribute, relationship or package of the covered
// type, or a source that reports CIs (when it last did), a comparison worded for its schema (an enum is a drop-down, a time
// is "24 hours ago") and a value; the filter it makes shows under it. "as
// text" edits the filter itself, "guided" goes back when it parses. The
// server's complaint about a filter shows on its row. A requirement can be
// a group of rows of which one must hold ("or…"). A package row suggests
// the names hosts have and warns when no covered CI has the one typed.
import { Fragment, useEffect, useRef, useState, type ReactNode } from 'react';
import { optionText } from '../ciform/fields';
import {
  NO_VALUE_OPS, REL_TIME_RE, SOURCE_RE, TIME_UNITS, classOf, filterText, opsFor, packageMatch, parseFilter, valueText, withOp, withSubject,
  type PackageLookup, type PackageName, type Requirement, type Row, type Subjects,
} from './model';

const LOOKUP_DELAY = 300; // ms after the last keystroke
const SUGGESTED = 5;

// Packages is what a package row needs to suggest names: the lookup, and
// the covered types in words for its warning ("vm or server"; empty: any).
export interface Packages {
  lookup: PackageLookup;
  scope: string;
}
import { kindsOf } from '../schema';

export function ConditionList({ id, rows, onChange, subjects, addLabel, empty, rowErrors, listError, newRow, packages }: {
  id: string;
  rows: Row[];
  onChange(rows: Row[], edited?: number): void;
  subjects: Subjects;
  addLabel: string;
  empty: string;
  rowErrors: Map<number, string>;
  listError?: string;
  newRow(): Row;
  packages?: Packages;
}) {
  const [focusId, setFocusId] = useState<number | null>(null);
  const addBtn = useRef<HTMLButtonElement>(null);
  return (
    <div className="cond-wrap">
      {rows.length === 0 ? <p className="muted cond-empty">{empty}</p> : null}
      <ol className="cond-list" id={id}>
        {rows.map((r) => (
          <ConditionRow
            key={r.id}
            rid={id + '-' + r.id}
            row={r}
            subjects={subjects}
            packages={packages}
            autoFocus={focusId === r.id}
            error={rowErrors.get(r.id)}
            onChange={(n) => onChange(rows.map((x) => (x.id === r.id ? n : x)), r.id)}
            onRemove={() => {
              onChange(rows.filter((x) => x.id !== r.id), r.id);
              addBtn.current?.focus();
            }}
          />
        ))}
      </ol>
      {listError ? <div className="field-error">{listError}</div> : null}
      <div className="cond-add">
        <button ref={addBtn} type="button" className="btn btn-small" onClick={() => {
          const n = newRow();
          setFocusId(n.id);
          onChange([...rows, n]);
        }}>+ {addLabel}</button>
      </div>
    </div>
  );
}

// RequirementList is "What must each one have?": requirements that must
// all hold, each a row or a group of rows of which one must hold. "or…" on
// a row turns it into a group with a new alternative; removing a group's
// last alternative but one makes it a plain row again.
export function RequirementList({ id, reqs, onChange, subjects, empty, rowErrors, listError, newRow, packages }: {
  id: string;
  reqs: Requirement[];
  onChange(reqs: Requirement[], edited?: number): void;
  subjects: Subjects;
  empty: string;
  rowErrors: Map<number, string>;
  listError?: string;
  newRow(): Row;
  packages?: Packages;
}) {
  const [focusId, setFocusId] = useState<number | null>(null);
  const addBtn = useRef<HTMLButtonElement>(null);
  const setRows = (q: Requirement, rows: Row[], edited?: number) =>
    onChange(rows.length ? reqs.map((x) => (x.id === q.id ? { ...x, rows } : x)) : reqs.filter((x) => x.id !== q.id), edited);
  const addAlt = (q: Requirement) => {
    const n = newRow();
    setFocusId(n.id);
    setRows(q, [...q.rows, n]);
  };
  const row = (q: Requirement, r: Row, tools?: ReactNode) => (
    <ConditionRow
      key={r.id}
      rid={id + '-' + r.id}
      row={r}
      subjects={subjects}
      packages={packages}
      autoFocus={focusId === r.id}
      error={rowErrors.get(r.id)}
      tools={tools}
      onChange={(n) => setRows(q, q.rows.map((x) => (x.id === r.id ? n : x)), r.id)}
      onRemove={() => {
        setRows(q, q.rows.filter((x) => x.id !== r.id), r.id);
        addBtn.current?.focus();
      }}
    />
  );
  return (
    <div className="cond-wrap">
      {reqs.length === 0 ? <p className="muted cond-empty">{empty}</p> : null}
      <ol className="cond-list" id={id}>
        {reqs.map((q) => (q.rows.length === 1 ? row(q, q.rows[0], (
          <button type="button" className="btn btn-small btn-link" title="Add an alternative: this or another must hold"
            onClick={() => addAlt(q)}>or…</button>
        )) : (
          <li key={q.id} className="cond-group">
            <div className="cond-group-head" id={id + '-g' + q.id}>One of these must hold</div>
            <ol className="cond-list cond-alts" aria-labelledby={id + '-g' + q.id}>
              {q.rows.map((r, i) => (
                <Fragment key={r.id}>
                  {i ? <li className="cond-or" aria-hidden="true"><span>or</span></li> : null}
                  {row(q, r)}
                </Fragment>
              ))}
            </ol>
            <div className="cond-add">
              <button type="button" className="btn btn-small" onClick={() => addAlt(q)}>+ or…</button>
            </div>
          </li>
        )))}
      </ol>
      {listError ? <div className="field-error">{listError}</div> : null}
      <div className="cond-add">
        <button ref={addBtn} type="button" className="btn btn-small" onClick={() => {
          const n = newRow();
          setFocusId(n.id);
          onChange([...reqs, { id: n.id, rows: [n] }]);
        }}>+ Add a requirement</button>
      </div>
    </div>
  );
}

function ConditionRow({ rid, row: r, subjects, autoFocus, error, onChange, onRemove, tools, packages }: {
  rid: string;
  row: Row;
  subjects: Subjects;
  autoFocus: boolean;
  error?: string;
  onChange(r: Row): void;
  onRemove(): void;
  tools?: ReactNode;
  packages?: Packages;
}) {
  const [parseError, setParseError] = useState('');
  const isRaw = r.raw !== undefined;
  const code = filterText(r);
  const names = usePackageNames(packages, r.pkg && !isRaw ? r.key : '');

  const toRaw = () => { setParseError(''); onChange({ ...r, raw: filterText(r) }); };
  const toGuided = () => {
    const p = parseFilter((r.raw || '').trim());
    if (!p) {
      setParseError('Not a filter the guided form can show: [intended.|observed.]key:op[:value], [kind.]rel.name:op[:value], pkg.package:op[:version] or seen.source:op[:time].');
      return;
    }
    setParseError('');
    onChange({ id: r.id, ...p });
  };

  return (
    <li className={'cond' + (error ? ' is-invalid' : '')}>
      <div className="cond-line">
        {isRaw ? (
          <input
            id={rid + '-raw'}
            type="text"
            className="mono cond-raw"
            spellCheck={false}
            autoComplete="off"
            aria-label="Filter"
            placeholder="[intended.|observed.]key:op[:value]"
            autoFocus
            value={r.raw}
            aria-invalid={error || parseError ? true : undefined}
            onChange={(e) => onChange({ ...r, raw: e.target.value })}
          />
        ) : (
          <Guided rid={rid} row={r} subjects={subjects} autoFocus={autoFocus} onChange={onChange} names={names?.names} />
        )}
        <span className="cond-tools">
          {tools}
          {isRaw
            ? <button type="button" className="btn btn-small btn-link" title="Back to the guided form" onClick={toGuided}>guided</button>
            : <button type="button" className="btn btn-small btn-link" title="Edit this condition as filter text" onClick={toRaw}>as text</button>}
          <button type="button" className="btn btn-small cond-remove" title="Remove this condition" aria-label="Remove this condition" onClick={onRemove}>×</button>
        </span>
      </div>
      {isRaw ? null : <code className="cond-code">{code || '…'}</code>}
      {names && names.q === r.key.trim() ? <PackageHint row={r} names={names.names} scope={packages?.scope || ''} onPick={(name) => onChange({ ...r, key: name })} /> : null}
      {parseError ? <div className="field-error">{parseError}</div> : null}
      {error ? <div className="field-error" role="alert">{error}</div> : null}
    </li>
  );
}

// usePackageNames looks up the package names containing q (two
// characters or more), a moment after the last change; null until known.
function usePackageNames(packages: Packages | undefined, q: string): { q: string; names: PackageName[] } | null {
  const [state, setState] = useState<{ q: string; names: PackageName[] } | null>(null);
  const text = q.trim();
  useEffect(() => {
    if (!packages || text.length < 2) { setState(null); return; }
    let live = true;
    const t = setTimeout(() => {
      packages.lookup(text).then((names) => { if (live) setState({ q: text, names }); }, () => { if (live) setState(null); });
    }, LOOKUP_DELAY);
    return () => { live = false; clearTimeout(t); };
  }, [packages, text]);
  return state;
}

// PackageHint says how many covered CIs have the package named, or, when
// none has it by that exact name, which names they do have that contain it.
function PackageHint({ row: r, names, scope, onPick }: { row: Row; names: PackageName[]; scope: string; onPick(name: string): void }) {
  const hit = packageMatch(names, r.key);
  const who = scope || 'CI';
  if (hit) {
    return <div className="help cond-hint">Installed on {hit.cis} {hit.cis === 1 ? who : who === 'CI' ? 'CIs' : 'CIs (' + who + ')'}.</div>;
  }
  const others = names.slice(0, SUGGESTED);
  return (
    <div className="cond-hint is-warn" role="status">
      No {who} has a package named exactly <strong>{r.key.trim()}</strong>; names must match as installed (ignoring case).
      {others.length ? (
        <span className="cond-suggest">
          {' '}Did you mean{' '}
          {others.map((n, i) => (
            <Fragment key={n.name}>
              {i ? ', ' : ''}
              <button type="button" className="btn-inline" onClick={() => onPick(n.name)}>{n.name}</button>
              <span className="muted"> ({n.cis})</span>
            </Fragment>
          ))}?
        </span>
      ) : ' Check the name on a host\'s Packages tab.'}
    </div>
  );
}

function Guided({ rid, row: r, subjects, autoFocus, onChange, names }: {
  rid: string;
  row: Row;
  subjects: Subjects;
  autoFocus: boolean;
  onChange(r: Row): void;
  names?: PackageName[];
}) {
  const cur = r.pkg ? 'pkg:' : r.seen ? 'seen:' : r.key ? (r.rel ? 'rel:' : 'attr:') + r.key : '';
  const known = r.pkg || r.seen || r.key === '' || (r.rel ? subjects.rels.has(r.key) : subjects.attrs.has(r.key));
  const s = !r.rel && !r.pkg && !r.seen ? subjects.attrs.get(r.key) : undefined;
  const kinds = s ? kindsOf(s.prop) : ['intended', 'observed'];
  const ops = r.key || r.pkg || r.seen ? opsFor(r, subjects) : [];
  return (
    <span className="cond-guided">
      <select
        id={rid + '-subj'}
        className="cond-subj"
        aria-label="Attribute, relationship, package or source"
        autoFocus={autoFocus}
        value={cur}
        onChange={(e) => onChange(withSubject(r, e.target.value, subjects))}
      >
        <option value="" disabled>choose…</option>
        {subjects.attrs.size ? (
          <optgroup label="Attributes">
            {[...subjects.attrs.values()].map((a) => <option key={a.key} value={'attr:' + a.key}>{a.key}</option>)}
          </optgroup>
        ) : null}
        {subjects.rels.size ? (
          <optgroup label="Relationships">
            {[...subjects.rels.values()].map((x) => <option key={x.key} value={'rel:' + x.key}>{x.text}</option>)}
          </optgroup>
        ) : null}
        <optgroup label="Packages"><option value="pkg:">installed package…</option></optgroup>
        <optgroup label="Sources"><option value="seen:">reported by a source…</option></optgroup>
        {known ? null : <option value={cur}>{r.key} (not on this type)</option>}
      </select>
      {r.pkg ? (
        <input
          id={rid + '-pkg'}
          type="text"
          className="cond-pkg"
          aria-label="Package name"
          placeholder="package name, as installed"
          autoComplete="off"
          spellCheck={false}
          list={names && names.length ? rid + '-pkgs' : undefined}
          value={r.key}
          onChange={(e) => onChange({ ...r, key: e.target.value.trimStart() })}
          onBlur={(e) => { if (e.target.value !== e.target.value.trim()) onChange({ ...r, key: e.target.value.trim() }); }}
        />
      ) : null}
      {r.pkg && names && names.length ? (
        <datalist id={rid + '-pkgs'}>
          {names.map((n) => <option key={n.name} value={n.name}>{n.cis} {n.cis === 1 ? 'CI' : 'CIs'}</option>)}
        </datalist>
      ) : null}
      {r.seen ? (
        <input
          id={rid + '-src'}
          type="text"
          className="mono cond-src"
          aria-label="Ingest source"
          title="The source a collector posts as (POST /api/ingest/{source}): agent, proxmox, …"
          placeholder="agent"
          autoComplete="off"
          spellCheck={false}
          value={r.key}
          aria-invalid={r.key !== '' && !SOURCE_RE.test(r.key) ? true : undefined}
          onChange={(e) => onChange({ ...r, key: e.target.value.trim() })}
        />
      ) : null}
      {r.key && !r.pkg && !r.seen ? (
        <select
          id={rid + '-kind'}
          aria-label="Which value"
          title={r.rel
            ? 'Count links with an edge of any kind, or only intended (declared) or observed (collected) ones'
            : 'Best value: observed if there is one, else intended. Or compare only the intended (declared) or observed (collected) value'}
          value={r.kind}
          onChange={(e) => onChange({ ...r, kind: e.target.value })}
        >
          <option value="">{r.rel ? 'any edge' : 'best value'}</option>
          {['intended', 'observed'].filter((k) => kinds.includes(k) || r.kind === k).map((k) => (
            <option key={k} value={k}>{k} {r.rel ? 'edges' : 'value'}</option>
          ))}
        </select>
      ) : null}
      {ops.length ? (
        <select id={rid + '-op'} aria-label="Comparison" value={r.op} onChange={(e) => onChange(withOp(r, e.target.value, subjects))}>
          {ops.map(([o, label]) => <option key={o} value={o}>{label}</option>)}
        </select>
      ) : null}
      <ValueControl rid={rid} row={r} subjects={subjects} onChange={(value) => onChange({ ...r, value })} />
    </span>
  );
}

// ValueControl is the value a row compares with, as its subject and op say.
function ValueControl({ rid, row: r, subjects, onChange }: { rid: string; row: Row; subjects: Subjects; onChange(v: string): void }) {
  if (NO_VALUE_OPS.includes(r.op) || !r.key) return null;
  if (r.seen) return <TimeValue rid={rid} value={r.value} onChange={onChange} />;
  if (r.pkg) {
    return (
      <span className="cond-value">
        <input id={rid + '-val'} type="text" className="mono" aria-label="Version" placeholder="version" autoComplete="off" spellCheck={false}
          value={r.value} onChange={(e) => onChange(e.target.value.trim())} />
      </span>
    );
  }
  if (r.rel) {
    return (
      <span className="cond-value">
        {r.op === 'contains'
          ? <input id={rid + '-val'} type="text" aria-label="CI name" placeholder="CI name" autoComplete="off" spellCheck={false}
            value={r.value} onChange={(e) => onChange(e.target.value.trim())} />
          : <input id={rid + '-val'} type="number" className="cond-num" aria-label="Count" min={0} step={1} inputMode="numeric"
            value={r.value} onChange={(e) => onChange(e.target.value.trim())} />}
      </span>
    );
  }
  const c = classOf(r, subjects);
  const values = c.cls === 'array' && r.op !== 'contains' ? null : c.values;
  if (values && values.length) {
    const allowed = values.some((v) => valueText(v) === r.value);
    return (
      <span className="cond-value">
        <select id={rid + '-val'} aria-label="Value" value={r.value} onChange={(e) => onChange(e.target.value)}>
          {values.map((v) => <option key={valueText(v)} value={valueText(v)}>{c.prop ? optionText(c.prop, v) : valueText(v)}</option>)}
          {allowed ? null : <option value={r.value}>{r.value} (not allowed)</option>}
        </select>
      </span>
    );
  }
  if (c.cls === 'time') return <TimeValue key={r.key} rid={rid} value={r.value} onChange={onChange} />;
  return (
    <span className="cond-value">
      <input id={rid + '-val'} type={c.cls === 'number' ? 'number' : 'text'} className={c.cls === 'number' ? 'cond-num' : undefined}
        step={c.cls === 'number' ? 'any' : undefined} aria-label="Value" autoComplete="off" spellCheck={false}
        value={r.value} onChange={(e) => onChange(e.target.value.trim())} />
    </span>
  );
}

// TimeValue is a time as "24 hours ago", "3 days from now" or an exact
// time (anything the server reads: 2026-01-31, now-1h30m).
function TimeValue({ rid, value, onChange }: { rid: string; value: string; onChange(v: string): void }) {
  const m = REL_TIME_RE.exec(value);
  const [mode, setMode] = useState<'ago' | 'ahead' | 'exact'>(() => (value === '' ? 'ago' : m ? (m[1] === '+' ? 'ahead' : 'ago') : 'exact'));
  const [num, setNum] = useState(() => (m && m[2] ? m[2] : value === '' ? '24' : '0'));
  const [unit, setUnit] = useState(() => (m && m[3] ? m[3] : 'h'));
  const [exact, setExact] = useState(() => (mode === 'exact' ? value : ''));
  const emit = (md: string, n: string, u: string, ex: string) => {
    if (md === 'exact') { onChange(ex.trim()); return; }
    const k = Math.max(0, Math.floor(Number(n) || 0));
    onChange(k === 0 ? 'now' : 'now' + (md === 'ago' ? '-' : '+') + k + u);
  };
  return (
    <span className="cond-value">
      {mode !== 'exact' ? (
        <>
          <input id={rid + '-val'} type="number" className="cond-num" aria-label="How long" min={0} step={1} inputMode="numeric"
            value={num} onChange={(e) => { setNum(e.target.value); emit(mode, e.target.value, unit, exact); }} />
          <select aria-label="Unit" value={unit} onChange={(e) => { setUnit(e.target.value); emit(mode, num, e.target.value, exact); }}>
            {TIME_UNITS.map(([u, label]) => <option key={u} value={u}>{label}</option>)}
          </select>
        </>
      ) : null}
      <select aria-label="Ago, from now or an exact time" value={mode}
        onChange={(e) => { const md = e.target.value as typeof mode; setMode(md); emit(md, num, unit, exact); }}>
        <option value="ago">ago</option>
        <option value="ahead">from now</option>
        <option value="exact">exact time…</option>
      </select>
      {mode === 'exact' ? (
        <input type="text" aria-label="Time" placeholder="2026-01-31 or now-1h30m" autoComplete="off" spellCheck={false}
          value={exact} onChange={(e) => { setExact(e.target.value); emit(mode, num, unit, e.target.value); }} />
      ) : null}
    </span>
  );
}
