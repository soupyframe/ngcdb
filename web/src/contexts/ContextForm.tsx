// SPDX-License-Identifier: AGPL-3.0-only

// The config context form: #/contexts/new[?scope_kind=&scope_key=&scope_value=]
// and #/contexts/<name>/edit. It answers "which CIs get which variables?":
// a name, a scope (kind, plus the attribute for an attribute scope, the
// value to match, or the CI for an instance scope), a weight and the data
// as a JSON object. The form checks what it can; the server decides, and
// its "key: message" errors show on their field. Creating POSTs, editing
// PUTs (an idempotent upsert); both as source "ui".
import { useEffect, useId, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react';
import type { Host } from '../host';
import type { CIType } from '../schema';
import { Card, Crumbs, ErrorBox, Head } from '../ui/parts';
import { problemsOfError, splitProblems } from '../ciform/fields';
import {
  CTX_NAME_RE, SCOPE_HELP, SCOPE_KINDS, SCOPE_LABELS, WEIGHT_HELP, attributeChoices, ctxHref, scopeKindOf, type Context,
} from './model';
import { CIChoice } from './Rendered';

const UI_SOURCE = 'ui';
const KEYS = new Set(['name', 'description', 'scope_kind', 'scope_key', 'scope_value', 'scope_ci', 'weight', 'data']);

interface Draft {
  name: string;
  description: string;
  kind: string;
  key: string;
  value: string;
  ci: string;
  weight: string;
  data: string;
}

export function ContextFormPage({ host }: { host: Host }) {
  const name = host.id;
  const [c, setC] = useState<Context | null>(null);
  const [types, setTypes] = useState<CIType[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  useEffect(() => {
    Promise.all([
      name ? host.api<Context>('/config-contexts/' + encodeURIComponent(name)) : Promise.resolve(null),
      host.api<CIType[]>('/types').catch(() => [] as CIType[]),
    ]).then(([cc, tt]) => {
      setC(cc);
      setTypes(tt);
      document.title = (cc ? 'Edit ' + cc.name : 'New config context') + ' · ngcdb';
    }).catch(setError);
  }, [host, name]);
  useEffect(() => { if (types) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true }); }, [types]);

  if (error) return <div className="r-page"><Crumbs trail={[['Config contexts', '#/contexts'], [name || 'New', null]]} /><ErrorBox error={error} /></div>;
  if (!types) return <p className="loading" role="status">Loading…</p>;
  return <ContextForm host={host} c={c} types={types} />;
}

function Field({ id, label, help, error, wide, children }: {
  id: string;
  label: string;
  help?: ReactNode;
  error?: string;
  wide?: boolean;
  children: ReactNode;
}) {
  return (
    <div className={'field form-field r-field' + (wide ? ' wide' : '')}>
      <div className="r-field-label">
        <label htmlFor={id}>{label}</label>
        {help ? (
          <details className="r-field-more">
            <summary aria-label={'About ' + label}>?</summary>
            <div className="r-field-about">{help}</div>
          </details>
        ) : null}
      </div>
      {children}
      {error ? <div id={id + '-err'} className="field-error">{error}</div> : null}
    </div>
  );
}

function ContextForm({ host, c, types }: { host: Host; c: Context | null; types: CIType[] }) {
  const uid = useId();
  const q = host.query;
  const [f, setF] = useState<Draft>(() => {
    const kind = c ? c.scope_kind : SCOPE_KINDS.includes(scopeKindOf(q.get('scope_kind'))) ? scopeKindOf(q.get('scope_kind')) : 'global';
    const value = c ? c.scope_value : q.get('scope_value') || '';
    return {
      name: c?.name || '',
      description: c?.description || '',
      kind,
      key: c ? c.scope_key || '' : q.get('scope_key') || '',
      value: kind === 'instance' ? '' : value,
      ci: kind === 'instance' ? value.toLowerCase() : '',
      weight: String(c?.weight ?? 0),
      data: JSON.stringify(c?.data || {}, null, 2),
    };
  });
  const [errors, setErrors] = useState<Map<string, string>>(new Map());
  const [summary, setSummary] = useState<{ title: string; items: string[] } | null>(null);
  const [busy, setBusy] = useState(false);
  const errRef = useRef<HTMLDivElement>(null);
  useEffect(() => { if (summary) errRef.current?.focus(); }, [summary]);

  const attrs = useMemo(() => attributeChoices(types), [types]);
  const attr = f.kind === 'attribute' ? f.key.trim() : f.kind;
  const choice = attrs.get(attr);
  const set = (k: keyof Draft, field: string) => (v: string) => {
    setF((p) => ({ ...p, [k]: v }));
    setErrors((m) => { if (!m.has(field)) return m; const n = new Map(m); n.delete(field); return n; });
  };
  const id = (k: string) => uid + '-' + k;
  const inv = (k: string) => (errors.has(k) ? { 'aria-invalid': true, 'aria-describedby': id(k) + '-err' } : {});

  const show = (title: string, problems: string[]) => {
    // The server names an instance scope's CI scope_value; show it on the CI.
    const mapped = problems.map((p) => (f.kind === 'instance' ? p.replace(/^scope_value: /, 'scope_ci: ') : p));
    const { general, byKey } = splitProblems(mapped, KEYS);
    setErrors(new Map([...byKey].map(([k, v]) => [k, v.join('; ')])));
    setSummary({ title, items: [...general, ...[...byKey].map(([k, v]) => k.replace(/_/g, ' ') + ': ' + v.join('; '))] });
  };

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    setSummary(null);
    setErrors(new Map());
    const problems: string[] = [];
    const ctxName = f.name.trim();
    if (!CTX_NAME_RE.test(ctxName)) problems.push('name: use lower case letters, digits, ".", "_" and "-", starting with a letter or digit');
    const kind = f.kind;
    let scopeValue = '';
    if (kind === 'instance') {
      scopeValue = f.ci;
      if (!scopeValue) problems.push('scope_ci: choose the CI this context applies to');
    } else if (kind !== 'global') {
      scopeValue = f.value.trim();
      if (!scopeValue) problems.push('scope_value: ' + (kind === 'attribute' ? 'an ' : 'a ') + kind + ' context needs a value to match');
    }
    const scopeKey = kind === 'attribute' ? f.key.trim() : '';
    if (kind === 'attribute' && !/^[a-z][a-z0-9_]{0,62}$/.test(scopeKey)) problems.push('scope_key: name the attribute to match, for example db_engine');
    const weight = Number(f.weight.trim() || '0');
    if (!Number.isInteger(weight)) problems.push('weight: must be a whole number');
    let data: unknown = {};
    try {
      data = f.data.trim() === '' ? {} : JSON.parse(f.data);
      if (!data || typeof data !== 'object' || Array.isArray(data)) problems.push('data: must be a JSON object, {…}');
    } catch (e) {
      problems.push('data: not valid JSON (' + (e as Error).message + ')');
    }
    if (problems.length) { show('Fix these before saving:', problems); return; }

    const body: Record<string, unknown> = {
      name: ctxName, description: f.description.trim(), scope_kind: kind, scope_value: scopeValue, weight, data, source: UI_SOURCE,
    };
    if (scopeKey) body.scope_key = scopeKey;
    setBusy(true);
    try {
      if (!c) {
        await host.api('/config-contexts', { method: 'POST', body });
        host.changed();
        host.go(ctxHref(ctxName), 'Created config context ' + ctxName + '.');
      } else {
        const res = await host.api<{ result?: string }>('/config-contexts/' + encodeURIComponent(c.name), { method: 'PUT', body });
        if (res?.result !== 'unchanged') host.changed();
        host.go(ctxHref(c.name), res?.result === 'unchanged' ? 'Nothing changed.' : 'Saved ' + c.name + '.');
      }
    } catch (e) {
      setBusy(false);
      show(c ? 'Not saved:' : 'Not created:', problemsOfError(e));
    }
  };

  const valueHelp = f.kind === 'tag'
    ? 'A tag, for example pci.'
    : choice?.values.length
      ? 'One of: ' + choice.values.map((v) => (choice.labels[v] ? v + ' (' + choice.labels[v] + ')' : v)).join(', ') + '.'
      : 'The ' + (attr || 'attribute') + ' value to match.';

  return (
    <div className="r-page r-ciform">
      <Crumbs trail={[
        ['Config contexts', '#/contexts'],
        ...(c ? [[c.name, ctxHref(c.name)], ['Edit', null]] as [string, string | null][] : [['New', null]] as [string, string | null][]),
      ]} />
      <Head title={c ? 'Edit ' + c.name : 'New config context'} sub="Variables for the CIs its scope matches" />
      <form className="r-form" noValidate onSubmit={submit}>
        {summary ? (
          <div className="error-box" role="alert" tabIndex={-1} ref={errRef}>
            <strong>{summary.title}</strong>
            <ul>{summary.items.map((p, i) => <li key={i}>{p}</li>)}</ul>
          </div>
        ) : null}
        <p className="r-notice">
          Contexts are kept as YAML in Git: a change made here shows in <code>ngcdbctl context diff</code> until
          it is exported and committed, and the next <code>context apply -prune</code> reverts it.
        </p>
        <Card title="Context">
          <div className="form-grid">
            <Field id={id('name')} label="Name" error={errors.get('name')}
              help={c ? 'The name is the context\'s address; to rename, create a new context and delete this one.' : 'Lower case letters, digits, ".", "_" and "-".'}>
              <input id={id('name')} type="text" required autoComplete="off" spellCheck={false} readOnly={!!c} className="mono"
                value={f.name} onChange={(e) => set('name', 'name')(e.target.value)} {...inv('name')} />
            </Field>
            <Field id={id('description')} label="Description" error={errors.get('description')}>
              <input id={id('description')} type="text" autoComplete="off" value={f.description}
                onChange={(e) => set('description', 'description')(e.target.value)} {...inv('description')} />
            </Field>
            <Field id={id('kind')} label="Scope" error={errors.get('scope_kind')}
              help={<>{SCOPE_HELP[f.kind]}<div>Merge order: {SCOPE_KINDS.join(' → ')}.</div></>}>
              <select id={id('kind')} value={f.kind} onChange={(e) => set('kind', 'scope_kind')(e.target.value)} {...inv('scope_kind')}>
                {SCOPE_KINDS.map((k) => <option key={k} value={k}>{SCOPE_LABELS[k]}</option>)}
              </select>
            </Field>
            <Field id={id('weight')} label="Weight" error={errors.get('weight')} help={WEIGHT_HELP}>
              <input id={id('weight')} type="number" step={1} inputMode="numeric" value={f.weight}
                onChange={(e) => set('weight', 'weight')(e.target.value)} {...inv('weight')} />
            </Field>
            {f.kind === 'attribute' ? (
              <Field id={id('key')} label="Attribute" error={errors.get('scope_key')} help="The CI attribute to match, for example db_engine.">
                <input id={id('key')} type="text" autoComplete="off" spellCheck={false} className="mono" list={id('keys')}
                  value={f.key} onChange={(e) => set('key', 'scope_key')(e.target.value)} {...inv('scope_key')} />
                <datalist id={id('keys')}>{[...attrs.keys()].sort().map((k) => <option key={k} value={k} />)}</datalist>
              </Field>
            ) : null}
            {f.kind !== 'global' && f.kind !== 'instance' ? (
              <Field id={id('value')} label="Matches" error={errors.get('scope_value')} help={valueHelp}>
                <input id={id('value')} type="text" autoComplete="off" spellCheck={false} className="mono" list={id('values')}
                  value={f.value} onChange={(e) => set('value', 'scope_value')(e.target.value)} {...inv('scope_value')} />
                <datalist id={id('values')}>
                  {(choice?.values || []).map((v) => <option key={v} value={v} label={choice?.labels[v]} />)}
                </datalist>
              </Field>
            ) : null}
            {f.kind === 'instance' ? (
              <div className="field form-field wide">
                <CIChoice host={host} chosen={f.ci} onChange={set('ci', 'scope_ci')} label="CI" />
                {errors.get('scope_ci') ? <div className="field-error">{errors.get('scope_ci')}</div> : null}
              </div>
            ) : null}
            <Field id={id('data')} label="Data (JSON object)" error={errors.get('data')} wide
              help={'Top-level keys are Ansible variable names; "ngcdb" is reserved. Objects merge key by key with other contexts; lists and scalars replace.'}>
              <textarea id={id('data')} className="mono" rows={14} spellCheck={false}
                placeholder={'{\n  "ntp": {"servers": ["ntp1.example.local"]}\n}'}
                value={f.data} onChange={(e) => set('data', 'data')(e.target.value)} {...inv('data')} />
            </Field>
          </div>
        </Card>
        <div className="form-actions">
          <button type="submit" className="btn btn-primary" disabled={busy}>{busy ? 'Saving…' : c ? 'Save changes' : 'Create context'}</button>
          <a className="btn" href={c ? ctxHref(c.name) : '#/contexts'}>Cancel</a>
        </div>
      </form>
    </div>
  );
}
