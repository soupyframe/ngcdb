// SPDX-License-Identifier: AGPL-3.0-only

// What the IPAM forms (address records, prefixes, VLANs) share: the
// server's problems split onto their fields with a summary above the form,
// and a labelled text field that shows its own problem.
import { useEffect, useRef, useState, type ReactNode } from 'react';
import { splitProblems } from '../ciform/fields';

export interface Problems {
  summary: { title: string; items: string[] } | null;
  err(key: string): string | undefined;
  // show puts "key: message" problems, and the IPAM store's
  // "key \"x\" is not …" ones, on their field; the rest go in the summary.
  show(title: string, problems: string[]): void;
  clear(): void;
  clearKey(key: string): void;
  summaryBox: ReactNode;
}

export function useProblems(keys: Set<string>): Problems {
  const [summary, setSummary] = useState<{ title: string; items: string[] } | null>(null);
  const [fieldErr, setFieldErr] = useState<Map<string, string>>(new Map());
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => { if (summary) ref.current?.focus(); }, [summary]);

  const show = (title: string, problems: string[]) => {
    const { general, byKey } = splitProblems(problems, keys);
    const marks = new Map([...byKey].map(([k, v]) => [k, v.join('; ')]));
    const rest = general.filter((p) => {
      const k = /^([a-z_]+) /.exec(p)?.[1];
      if (!k || !keys.has(k)) return true;
      marks.set(k, marks.has(k) ? marks.get(k) + '; ' + p : p);
      return false;
    });
    setFieldErr(marks);
    setSummary({ title, items: rest.length ? rest : ['See the fields marked below.'] });
  };
  return {
    summary,
    err: (k) => fieldErr.get(k),
    show,
    clear: () => { setSummary(null); setFieldErr(new Map()); },
    clearKey: (k) => setFieldErr((m) => { if (!m.has(k)) return m; const n = new Map(m); n.delete(k); return n; }),
    summaryBox: summary ? (
      <div className="error-box" role="alert" tabIndex={-1} ref={ref}>
        <strong>{summary.title}</strong>
        <ul>{summary.items.map((p, i) => <li key={i}>{p}</li>)}</ul>
      </div>
    ) : null,
  };
}

// TextField is a text input with its label, help and problem.
export function TextField({ id, label, value, onChange, error, placeholder, mono, help, inputMode }: {
  id: string;
  label: string;
  value: string;
  onChange(v: string): void;
  error?: string;
  placeholder?: string;
  mono?: boolean;
  help?: ReactNode;
  inputMode?: 'numeric';
}) {
  return (
    <div className="field form-field">
      <label htmlFor={id}>{label}</label>
      <input id={id} type="text" autoComplete="off" spellCheck={false} className={mono ? 'mono' : undefined}
        inputMode={inputMode} placeholder={placeholder} value={value} aria-invalid={error ? true : undefined}
        aria-describedby={[help ? id + '-help' : '', error ? id + '-err' : ''].filter(Boolean).join(' ') || undefined}
        onChange={(e) => onChange(e.target.value)} />
      {help ? <div id={id + '-help'} className="help">{help}</div> : null}
      {error ? <div id={id + '-err'} className="field-error">{error}</div> : null}
    </div>
  );
}

// useTitle sets the tab title and moves focus to the page's h1.
export function useTitle(title: string) {
  useEffect(() => {
    document.title = title + ' · ngcdb';
    (document.querySelector('.react-page h1') as HTMLElement | null)?.focus();
  }, [title]);
}
