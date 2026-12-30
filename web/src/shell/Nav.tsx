// SPDX-License-Identifier: AGPL-3.0-only

// The two-tier menu: an icon rail of areas, then a
// list for the chosen area. The CIs list groups types by their schema's
// x-ngcdb-menu-group and folds types with no CIs. Areas whose page filters itself (What if…,
// Change requests, Known errors, Compliance, Ingest runs, Audit log, Tokens, People) have no list, so the page gets the width.
import { useEffect, useState, type ReactNode } from 'react';
import { typeLabel, type CIType } from '../schema';
import { Count } from '../ui/parts';
import { CI_LIMIT, allCIs, allCompliance, allEdgeDrift, allProposals, allTypes, failingCIs, type Snapshot } from './data';
import { undeclaredCount } from '../dependencies/model';
import { icons } from './icons';
import type { Area } from './routes';

interface AreaDef {
  area: Area;
  label: string;
  href: string;
  admin?: boolean; // shown only to whoever has the admin scope
}

export const AREAS: AreaDef[] = [
  { area: 'cis', label: 'CIs', href: '#/' },
  { area: 'impact', label: 'What if…', href: '#/impact' },
  { area: 'ipam', label: 'IPAM', href: '#/ipam/prefixes' },
  { area: 'changes', label: 'Change requests', href: '#/change-requests' },
  { area: 'known', label: 'Known errors', href: '#/known-errors' },
  { area: 'compliance', label: 'Compliance', href: '#/compliance' },
  { area: 'ingest', label: 'Ingest runs', href: '#/ingest' },
  { area: 'model', label: 'Types and contexts', href: '#/types' },
  { area: 'audit', label: 'Audit log', href: '#/audit' },
  { area: 'tokens', label: 'Tokens', href: '#/tokens', admin: true },
  { area: 'people', label: 'People', href: '#/people', admin: true },
];

export function hasMenu(area: Area): boolean {
  return area === 'cis' || area === 'ipam' || area === 'model';
}

export function Rail({ area, admin, who, theme, onTheme, onSignOut }: {
  area: Area;
  admin: boolean;
  who: string; // who is signed in, '' until known
  theme: 'light' | 'dark';
  onTheme(): void;
  onSignOut(): void;
}) {
  const next = theme === 'dark' ? 'light' : 'dark';
  const account = 'Your account' + (who ? ': ' + who : '');
  return (
    <nav className="rail" aria-label="Areas">
      <a className="rail-brand" href="#/" aria-label="ngcdb overview">ng</a>
      {AREAS.filter((a) => admin || !a.admin).map((a) => (
        <a key={a.area} className="rail-item" href={a.href} aria-label={a.label} title={a.label}
          aria-current={a.area === area ? 'page' : undefined}>
          {icons[a.area]}
        </a>
      ))}
      <span className="rail-gap" />
      <button type="button" className="rail-item" onClick={onTheme} aria-label={'Switch to ' + next + ' theme'} title={'Switch to ' + next + ' theme'}>
        {theme === 'dark' ? icons.sun : icons.moon}
      </button>
      <a className="rail-item" href="#/account" aria-label={account} title={account} aria-current={area === 'account' ? 'page' : undefined}>
        {icons.account}
      </a>
      <button type="button" className="rail-item" onClick={onSignOut} aria-label="Sign out" title="Sign out">
        {icons.signOut}
      </button>
    </nav>
  );
}

interface MenuData {
  types: CIType[];
  all: Snapshot;
  failing: number | null; // null: the server has no /api/compliance
  proposals: number | null; // null: the server has no /api/proposals
  dependencies: number | null; // null: the server has no /api/edge-drift
}

function Item({ href, nav, current, label, count, warn }: {
  href: string;
  nav: string;
  current: string;
  label: string;
  count?: string | number;
  warn?: boolean;
}) {
  return (
    <li>
      <a href={href} aria-current={nav === current ? 'page' : undefined}>
        <span className="label" title={label}>{label}</span>
        {count !== undefined ? <Count n={count} className={'n' + (warn ? ' warn' : '')} /> : null}
      </a>
    </li>
  );
}

function Group({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section>
      <h2>{title}</h2>
      <ul>{children}</ul>
    </section>
  );
}

// MENU_GROUP is the keyword that puts a CI type in a folding group of the
// CIs menu; types without it are listed ungrouped,
// so a new type always shows up.
export const MENU_GROUP = 'x-ngcdb-menu-group';

function groupOf(t: CIType): string {
  const g = t.attribute_schema?.[MENU_GROUP];
  return typeof g === 'string' ? g.trim() : '';
}

// menuGroups sorts the types by label into their menu groups: '' (no
// group) first, then the groups by name.
export function menuGroups(types: CIType[]): Map<string, CIType[]> {
  const byGroup = new Map<string, CIType[]>();
  const sorted = [...types].sort((a, b) => typeLabel(a).localeCompare(typeLabel(b)));
  for (const t of sorted) {
    const key = groupOf(t);
    byGroup.set(key, [...(byGroup.get(key) || []), t]);
  }
  const names = [...byGroup.keys()].filter((g) => g !== '').sort((a, b) => a.localeCompare(b));
  return new Map([['', byGroup.get('') || []], ...names.map((g): [string, CIType[]] => [g, byGroup.get(g)!])]);
}

// FoldGroup is a menu group whose heading folds it.
function FoldGroup({ title, count, open, onToggle, children }: {
  title: string;
  count?: number;
  open: boolean;
  onToggle(): void;
  children: ReactNode;
}) {
  return (
    <section className="fold">
      <h2>
        <button type="button" className="fold-head" aria-expanded={open} onClick={onToggle}>
          <span className="label" title={title}>{title}</span>
          {count !== undefined ? <Count n={count} className="n" /> : null}
          {icons.chevron}
        </button>
      </h2>
      {open ? <ul>{children}</ul> : null}
    </section>
  );
}

// TypeList lists types with their counts. Types with no CIs fold into one
// muted "N empty types" line, unless one is the
// current page or the counts are unknown.
function TypeList({ types, counts, known, current, open, onToggle }: {
  types: CIType[];
  counts: Record<string, number>;
  known: boolean;
  current: string;
  open: boolean;
  onToggle(): void;
}) {
  const shown = types.filter((t) => !known || counts[t.name] || current === 'cis:' + t.name);
  const empty = types.filter((t) => !shown.includes(t));
  const item = (t: CIType) => (
    <Item key={t.name} href={'#/cis?type=' + encodeURIComponent(t.name)} nav={'cis:' + t.name} current={current}
      label={typeLabel(t)} count={known ? counts[t.name] || 0 : undefined} />
  );
  return (
    <>
      {shown.map(item)}
      {empty.length ? (
        <li>
          <button type="button" className="fold-more" aria-expanded={open} onClick={onToggle}>
            <span className="label">{empty.length + (empty.length === 1 ? ' empty type' : ' empty types')}</span>
            {icons.chevron}
          </button>
        </li>
      ) : null}
      {open ? empty.map(item) : null}
    </>
  );
}

// OPEN_KEY keeps which folds of the CIs menu this browser has opened.
const OPEN_KEY = 'ngcdb.menu.open';

function loadOpen(): string[] {
  try {
    const v: unknown = JSON.parse(localStorage.getItem(OPEN_KEY) || '[]');
    return Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : [];
  } catch {
    return [];
  }
}

// REFRESH_MS is how often the menu's counts are read again while the page
// is in view: ingest runs and other people change them too, not only
// writes made here.
export const REFRESH_MS = 60000;

// Menu is the list for the current area. version changes after a write,
// so the counts are read again; they are also read again every
// REFRESH_MS while the page is visible, and when it comes back into view
// (the shared data caches keep that from asking more than once a minute).
export function Menu({ area, nav, ci, version }: { area: Area; nav: string; ci?: string; version: number }) {
  const [data, setData] = useState<MenuData | null>(null);
  const [tick, setTick] = useState(0);
  const [opened, setOpened] = useState<string[]>(loadOpen);
  const isOpen = (key: string) => opened.includes(key);
  const keep = (next: string[]) => {
    setOpened(next);
    try { localStorage.setItem(OPEN_KEY, JSON.stringify(next)); } catch { /* not kept */ }
  };
  const toggle = (key: string) => keep(isOpen(key) ? opened.filter((k) => k !== key) : [...opened, key]);

  // The current page's type, and the menu group it is in: arriving at a
  // type in a folded group opens the group, which then folds as usual.
  let current = nav;
  if (area === 'cis' && ci && data) {
    const c = data.all.byID.get(ci);
    if (c) current = 'cis:' + c.type;
  }
  const hereType = data?.types.find((t) => current === 'cis:' + t.name);
  const hereGroup = hereType ? groupOf(hereType) : '';
  // Only arriving opens it: a fold closed by hand there stays closed.
  useEffect(() => {
    if (hereGroup && !opened.includes('group:' + hereGroup)) keep([...opened, 'group:' + hereGroup]);
  }, [hereGroup]); // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    if (area !== 'cis') return;
    const again = () => { if (document.visibilityState === 'visible') setTick((n) => n + 1); };
    const timer = window.setInterval(again, REFRESH_MS);
    document.addEventListener('visibilitychange', again);
    return () => {
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', again);
    };
  }, [area]);

  useEffect(() => {
    if (area !== 'cis') return;
    let live = true;
    // An older server has no /api/compliance: the count is then left out.
    Promise.all([allTypes(), allCIs(), allCompliance().catch(() => null), allProposals().catch(() => null), allEdgeDrift().catch(() => null)]).then(
      ([types, all, compliance, proposals, drift]) => {
        if (live) {
          setData({ types, all, failing: compliance ? failingCIs(compliance) : null,
            proposals: Array.isArray(proposals?.proposals) ? proposals.proposals.length : null,
            dependencies: Array.isArray(drift?.relationships) ? undeclaredCount(drift) : null });
        }
      },
      () => { /* the page itself reports what went wrong */ },
    );
    return () => { live = false; };
  }, [area, version, tick]);

  if (area === 'ipam') {
    return (
      <nav className="menu" aria-label="IPAM">
        <Group title="IPAM">
          <Item href="#/ipam/prefixes" nav="ipam:prefixes" current={nav} label="Prefixes" />
          <Item href="#/ipam/ranges" nav="ipam:ranges" current={nav} label="Ranges" />
          <Item href="#/ipam/vlans" nav="ipam:vlans" current={nav} label="VLANs" />
          <Item href="#/ipam/addresses" nav="ipam:addresses" current={nav} label="Address records" />
          <Item href="#/ipam/unknown" nav="ipam:unknown" current={nav} label="Unknown addresses" />
          <Item href="#/ipam/unseen" nav="ipam:unseen" current={nav} label="Unseen records" />
          <Item href="#/ipam/resolve" nav="ipam:resolve" current={nav} label="Resolve an address" />
        </Group>
      </nav>
    );
  }
  if (area === 'model') {
    return (
      <nav className="menu" aria-label="Types and contexts">
        <Group title="Types and contexts">
          <Item href="#/types" nav="types" current={nav} label="CI types" />
          <Item href="#/contexts" nav="contexts" current={nav} label="Config contexts" />
        </Group>
      </nav>
    );
  }

  // CIs: the types with counts (ungrouped first, then each menu group),
  // then what needs attention.
  const counts: Record<string, number> = {};
  let drifting = 0;
  let stale = 0;
  for (const c of data?.all.cis || []) {
    counts[c.type] = (counts[c.type] || 0) + 1;
    if (c.status === 'stale') stale++;
    if (c.status !== 'retired' && (c.drift || []).length) drifting++;
  }
  // Past one page of CIs the counts would be wrong, so none are shown.
  const known = !!data && !data.all.truncated;
  const n = (x: number) => (known ? x : undefined);
  const groups = menuGroups(data?.types || []);
  const typeItems = (types: CIType[], fold: string) => (
    <TypeList types={types} counts={counts} known={known} current={current}
      open={isOpen(fold)} onToggle={() => toggle(fold)} />
  );
  return (
    <nav className="menu" aria-label="CIs">
      <Group title="CIs">
        <Item href="#/" nav="home" current={current} label="Overview" />
        <Item href="#/cis" nav="cis:" current={current} label="All"
          count={data ? (data.all.truncated ? CI_LIMIT + '+' : data.all.cis.length) : undefined} />
        {typeItems(groups.get('') || [], 'empty:')}
      </Group>
      {[...groups].filter(([g]) => g !== '').map(([g, types]) => {
        const total = types.reduce((sum, t) => sum + (counts[t.name] || 0), 0);
        return (
          <FoldGroup key={g} title={g} count={n(total)} open={isOpen('group:' + g)}
            onToggle={() => toggle('group:' + g)}>
            {typeItems(types, 'empty:' + g)}
          </FoldGroup>
        );
      })}
      <Group title="Needs attention">
        <Item href="#/cis?drift=1" nav="attn:drift" current={current} label="Drifting" count={n(drifting)} warn={drifting > 0} />
        <Item href="#/cis?status=stale" nav="attn:stale" current={current} label="Stale" count={n(stale)} warn={stale > 0} />
        {data?.failing !== null ? (
          <Item href="#/compliance?view=cis" nav="compliance:cis" current={current} label="Non-compliant"
            count={data?.failing ?? undefined} warn={!!data?.failing} />
        ) : null}
        {data?.proposals !== null ? (
          <Item href="#/proposals" nav="attn:proposals" current={current} label="Proposed components"
            count={data?.proposals ?? undefined} />
        ) : null}
        {data?.dependencies !== null ? (
          <Item href="#/dependencies" nav="attn:dependencies" current={current} label="Undeclared dependencies"
            count={data?.dependencies ?? undefined} />
        ) : null}
      </Group>
      <Group title="Look up">
        <Item href="#/packages" nav="packages" current={current} label="Packages" />
      </Group>
    </nav>
  );
}
