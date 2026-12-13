// SPDX-License-Identifier: AGPL-3.0-only

// SchemaField draws one form field from its spec (fields.ts): the label,
// the widget, a "?" that opens the description with the key, type and
// limits (help stays behind the "?"), and what is
// wrong with the value: the server's error
// when it gave one, else what checking as you type finds once the field
// has been changed.
import { useId, useState, type ReactNode } from 'react';
import { keyLabel, resolve } from '../schema';
import { constraints, optionText, problemsOf, typeSummary, type Draft, type Spec } from './fields';

export function SchemaField({ spec, draft, onChange, error, badge, note }: {
  spec: Spec;
  draft: Draft;
  onChange(d: Draft): void;
  // The server's message for this field, shown until it is changed.
  error?: string;
  badge?: ReactNode;
  note?: ReactNode;
}) {
  const id = useId();
  const [touched, setTouched] = useState(false);
  const { kind, prop, root, key } = spec;
  // A long text is a textarea from the start; it doesn't switch while typing.
  const [long] = useState(() => typeof draft === 'string' && (draft.length > 80 || draft.includes('\n')));
  const change = (d: Draft) => {
    setTouched(true);
    onChange(d);
  };
  let live = touched ? problemsOf(spec, draft) : [];
  // An object's own fields show their problems; this one shows the rest
  // (a missing required field among them).
  if (kind === 'object') live = live.filter((m) => m.endsWith(': required') || !(spec.children || []).some((c) => m.startsWith(c.key + ': ')));
  // The server's messages about an object's own fields ("phone: …") go
  // to those fields; the rest stay on the object.
  let own = error || '';
  const childErr = new Map<string, string>();
  if (kind === 'object' && error) {
    const rest: string[] = [];
    for (const m of error.split('; ')) {
      const c = (spec.children || []).find((x) => m.startsWith(x.key + ': '));
      if (c) childErr.set(c.key, [childErr.get(c.key), m.slice(c.key.length + 2)].filter(Boolean).join('; '));
      else rest.push(m);
    }
    own = rest.join('; ');
  }
  const shown = own || (error ? '' : live.join('; '));
  const errId = id + '-err';
  const helpId = id + '-help';
  const desc = typeof prop.description === 'string' ? prop.description : '';
  const label = keyLabel(key, prop);
  const describedBy = [note ? helpId : null, shown ? errId : null].filter(Boolean).join(' ') || undefined;
  const common = { id, 'aria-describedby': describedBy, 'aria-invalid': shown ? true : undefined } as const;
  const s = typeof draft === 'string' ? draft : '';

  let input: ReactNode;
  switch (kind) {
    case 'enum': {
      const options = Array.isArray(prop.enum) ? (prop.enum as unknown[]) : [prop.const];
      input = (
        <select {...common} value={s} onChange={(e) => change(e.target.value)}>
          <option value="">(no value)</option>
          {options.map((o, i) => <option key={i} value={String(i)}>{optionText(prop, o)}</option>)}
          {spec.keep !== undefined ? <option value="keep">{JSON.stringify(spec.keep)} (not allowed by the schema)</option> : null}
        </select>
      );
      break;
    }
    case 'bool':
      input = (
        <select {...common} value={s} onChange={(e) => change(e.target.value)}>
          <option value="">(no value)</option>
          <option value="true">yes</option>
          <option value="false">no</option>
        </select>
      );
      break;
    case 'number':
      input = (
        <input
          {...common}
          type="text"
          inputMode={prop.type === 'integer' ? 'numeric' : 'decimal'}
          autoComplete="off"
          spellCheck={false}
          className="mono"
          value={s}
          onChange={(e) => change(e.target.value)}
        />
      );
      break;
    case 'string': {
      const fmt = (prop.format as string | undefined);
      input = long
        ? <textarea {...common} rows={3} spellCheck={false} value={s} onChange={(e) => change(e.target.value)} />
        : (
          <input
            {...common}
            type={fmt === 'email' ? 'email' : fmt === 'date' ? 'date' : 'text'}
            autoComplete="off"
            spellCheck={false}
            className={fmt && /^(ipv4|ipv6|uri|uuid|hostname)$/.test(fmt) ? 'mono' : undefined}
            placeholder={fmt === 'date-time' ? '2026-01-31T12:00:00Z' : undefined}
            value={s}
            onChange={(e) => change(e.target.value)}
          />
        );
      break;
    }
    case 'list':
      input = (
        <textarea
          {...common}
          rows={Math.min(8, Math.max(2, s.split('\n').length + 1))}
          spellCheck={false}
          placeholder="One item per line"
          value={s}
          onChange={(e) => change(e.target.value)}
        />
      );
      break;
    case 'multi': {
      const it = resolve(root, prop.items);
      const picked = new Set(Array.isArray(draft) ? draft : []);
      input = (
        <fieldset className="checks" aria-describedby={describedBy}>
          <legend className="visually-hidden">{label}</legend>
          {(it.enum as unknown[]).map((o, i) => (
            <label key={i}>
              <input
                type="checkbox"
                checked={picked.has(String(i))}
                onChange={(e) => {
                  const next = new Set(picked);
                  if (e.target.checked) next.add(String(i)); else next.delete(String(i));
                  change([...next].sort((a, b) => Number(a) - Number(b)));
                }}
              />{' '}{optionText(it, o)}
            </label>
          ))}
        </fieldset>
      );
      break;
    }
    case 'object': {
      const d = draft && typeof draft === 'object' && !Array.isArray(draft) ? draft : {};
      input = (
        <fieldset className="r-subfields" aria-describedby={describedBy}>
          <legend className="visually-hidden">{label}</legend>
          {(spec.children || []).map((c) => (
            <SchemaField
              key={c.key}
              spec={c}
              draft={d[c.key] ?? ''}
              onChange={(x) => change({ ...d, [c.key]: x })}
              error={childErr.get(c.key)}
              badge={Array.isArray(prop.required) && prop.required.includes(c.key) ? <span className="r-tag">required</span> : null}
            />
          ))}
        </fieldset>
      );
      break;
    }
    default:
      input = <textarea {...common} rows={Math.min(12, Math.max(3, s.split('\n').length + 1))} spellCheck={false} className="mono" placeholder="JSON" value={s} onChange={(e) => change(e.target.value)} />;
  }

  const cons = constraints(root, prop);
  const wide = kind === 'json' || kind === 'list' || kind === 'object';
  const grouped = kind === 'multi' || kind === 'object';
  return (
    <div className={'field form-field r-field' + (wide ? ' wide' : '')}>
      <div className="r-field-label">
        {grouped ? <span className="label">{label}</span> : <label htmlFor={id}>{label}</label>}
        {badge}
        <details className="r-field-more">
          <summary aria-label={'About ' + label}>?</summary>
          <div className="r-field-about">
            {desc ? <p className="r-field-desc">{desc}</p> : null}
            <span className="mono">{key}</span> · <span className="mono">{typeSummary(root, prop)}</span>
            {cons.map(([k, v]) => <div key={k}>{k} <code>{v}</code></div>)}
            {Array.isArray(prop.enum) && prop.enum.some((o) => optionText(prop, o) !== o) ? (
              <div>stored as {(prop.enum as unknown[]).map((o, i) => <span key={i}>{i ? ', ' : ''}<code>{String(o)}</code></span>)}</div>
            ) : null}
          </div>
        </details>
      </div>
      {input}
      {note ? <div id={helpId} className="help r-field-note">{note}</div> : null}
      {shown ? <div id={errId} className="field-error">{shown}</div> : null}
    </div>
  );
}
