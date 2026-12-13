// SPDX-License-Identifier: AGPL-3.0-only

// The page parts every ported page is built from.
import type { ReactNode } from 'react';

// Count is the number after a tab, heading or menu label. Screen readers
// hear it in brackets ("Changes (3)"), not run into the label
// ("Changes3"); on screen the badge alone shows. The space is a plain
// text node before the badge: names are trimmed per element, so one
// inside the hidden bracket would be lost.
export function Count({ n, className = 'r-count' }: { n: ReactNode; className?: string }) {
  return (
    <>
      {' '}
      <span className={className}>
        <span className="visually-hidden">(</span>
        {n}
        <span className="visually-hidden">)</span>
      </span>
    </>
  );
}

// Crumbs is the trail above a page more than one level deep.
export function Crumbs({ trail }: { trail: [string, string | null][] }) {
  return (
    <nav className="r-crumbs" aria-label="Breadcrumb">
      {trail.map(([label, href], i) => (
        <span key={i}>
          {i ? <span className="r-crumb-sep" aria-hidden="true"> / </span> : null}
          {href ? <a href={href}>{label}</a> : <span aria-current="page">{label}</span>}
        </span>
      ))}
    </nav>
  );
}

// Head is the page's h1, one muted line under it, one primary action and a
// separate danger action.
export function Head({ title, badge, sub, primary, danger, extra }: {
  title: string;
  badge?: ReactNode;
  sub?: ReactNode;
  primary?: ReactNode;
  danger?: ReactNode;
  extra?: ReactNode;
}) {
  return (
    <div className="r-head">
      <div className="r-head-main">
        <div className="r-title">
          <h1 tabIndex={-1}>{title}</h1>
          {badge}
        </div>
        {sub ? <div className="r-sub">{sub}</div> : null}
      </div>
      <div className="r-head-actions">
        {extra}
        {danger}
        {primary}
      </div>
    </div>
  );
}

// Facts are the tiles under the head: a label and a value each; a fact
// with no value is left out, not shown empty.
export function Facts({ facts }: { facts: { label: string; value: ReactNode }[] }) {
  if (!facts.length) return null;
  return (
    <dl className="r-facts">
      {facts.map((f) => (
        <div key={f.label} className="r-fact">
          <dt>{f.label}</dt>
          <dd>{f.value}</dd>
        </div>
      ))}
    </dl>
  );
}

export interface Attention {
  kind: 'drift' | 'stale' | 'policy' | 'undeclared' | 'failed' | 'known' | 'change' | 'proposal';
  title: string;
  body: ReactNode;
}

// NeedsAttention renders the closed list of things ngcdb has spotted
// (guide §2): nothing at all when there are none.
export function NeedsAttention({ items }: { items: Attention[] }) {
  if (!items.length) return null;
  return (
    <section className="r-attention" aria-label="Needs attention">
      <span className="r-attention-title">Needs attention</span>
      <ul>
        {items.map((a, i) => (
          <li key={i} className={'r-att-' + a.kind}>
            <strong>{a.title}</strong> {a.body}
          </li>
        ))}
      </ul>
    </section>
  );
}

// Tabs is a tab row; the page keeps which one is open (in the URL).
export function Tabs<T extends string>({ tabs, value, onChange, label }: {
  tabs: { id: T; label: string; count?: number }[];
  value: T;
  onChange(id: T): void;
  label: string;
}) {
  return (
    <div className="r-tabs" role="tablist" aria-label={label}>
      {tabs.map((t) => (
        <button
          key={t.id}
          type="button"
          role="tab"
          id={'tab-' + t.id}
          aria-selected={t.id === value}
          aria-controls={'panel-' + t.id}
          className={'r-tab' + (t.id === value ? ' is-on' : '')}
          onClick={() => onChange(t.id)}
        >
          {t.label}
          {t.count ? <Count n={t.count} /> : null}
        </button>
      ))}
    </div>
  );
}

export function Card({ title, count, children, actions }: { title?: string; count?: number; children: ReactNode; actions?: ReactNode }) {
  return (
    <section className="r-card">
      {title ? (
        <div className="r-card-head">
          <h2>{title}{count ? <Count n={count} /> : null}</h2>
          {actions}
        </div>
      ) : null}
      {children}
    </section>
  );
}

export function StatusBadge({ status }: { status: string }) {
  return <span className={'r-status r-status-' + status}>{status}</span>;
}

// SeverityBadge shows a compliance policy's severity (critical … low).
export function SeverityBadge({ severity }: { severity?: string }) {
  const s = severity || 'medium';
  return <span className={'r-status r-sev-' + s} title={'Severity: ' + s}>{s}</span>;
}

export function Empty({ children }: { children: ReactNode }) {
  return <p className="r-empty">{children}</p>;
}

export function ErrorBox({ error }: { error: unknown }) {
  const e = error as { message?: string; details?: string[] };
  return (
    <div className="error-box" role="alert">
      {e?.message || String(error)}
      {e?.details?.length ? <ul>{e.details.map((d) => <li key={d}>{d}</li>)}</ul> : null}
    </div>
  );
}
