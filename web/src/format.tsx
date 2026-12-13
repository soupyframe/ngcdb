// SPDX-License-Identifier: AGPL-3.0-only

// Formatting shared by the pages.
import type { ReactNode } from 'react';

const dtf = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' });
const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: 'auto' });

export function relative(date: Date): string {
  const secs = (date.getTime() - Date.now()) / 1000;
  const units: [Intl.RelativeTimeFormatUnit, number][] = [
    ['year', 31536000], ['month', 2592000], ['week', 604800], ['day', 86400], ['hour', 3600], ['minute', 60],
  ];
  for (const [unit, s] of units) {
    if (Math.abs(secs) >= s) return rtf.format(Math.round(secs / s), unit);
  }
  return rtf.format(Math.round(secs), 'second');
}

export function Time({ iso, rel }: { iso?: string | null; rel?: boolean }) {
  if (!iso) return <Dash />;
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return <span>{iso}</span>;
  return (
    <time dateTime={iso} title={rel ? `${dtf.format(d)} (${iso})` : iso}>
      {rel ? relative(d) : dtf.format(d)}
    </time>
  );
}

export function Dash() {
  return <span className="muted">—</span>;
}

export function scalarText(v: unknown): string {
  if (v === undefined || v === null) return '';
  if (typeof v === 'string') return v;
  if (Array.isArray(v) && v.every((x) => typeof x !== 'object' || x === null)) return v.join(', ');
  return JSON.stringify(v);
}

// actorText is who made a change: a person by their handle, a token as
// "token <name>", so that a person and a token of one name, or a token
// named "user:bob", can't be taken for each other (a handle has no spaces).
export function actorText(actor: string): string {
  if (actor.startsWith('user:')) return actor.slice(5);
  if (actor.startsWith('token:')) return 'token ' + actor.slice(6);
  return actor;
}

export function plural(n: number, one: string, many: string): string {
  return n === 1 ? one : many;
}

// KV is a two-column list of label and value; pairs with no value are left out.
export function KV({ pairs }: { pairs: [string, ReactNode][] }) {
  return (
    <dl className="kv">
      {pairs
        .filter(([, v]) => v !== undefined && v !== null && v !== '')
        .map(([k, v]) => [<dt key={k + ':k'}>{k}</dt>, <dd key={k + ':v'} className="value">{v}</dd>])}
    </dl>
  );
}

export function PageHead({ title, sub }: { title: string; sub?: ReactNode }) {
  return (
    <div className="page-head">
      <div>
        <h1 tabIndex={-1}>{title}</h1>
        {sub ? <div className="sub">{sub}</div> : null}
      </div>
    </div>
  );
}

// Segmented is a row of radio buttons; it calls onChange instead of
// navigating.
export function Segmented<T extends string>({ legend, name, options, value, onChange }: {
  legend: string;
  name: string;
  options: [T, string][];
  value: T;
  onChange(v: T): void;
}) {
  return (
    <fieldset className="segmented field">
      <legend>{legend}</legend>
      <div className="options">
        {options.map(([v, label]) => (
          <label key={v}>
            <input type="radio" name={name} value={v} checked={v === value} onChange={() => onChange(v)} />
            <span>{label}</span>
          </label>
        ))}
      </div>
    </fieldset>
  );
}
