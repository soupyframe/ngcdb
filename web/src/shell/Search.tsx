// SPDX-License-Identifier: AGPL-3.0-only

// The search box in the header: one box over the CI snapshot (name first,
// then owner, tags and attribute values), type and context names. It offers
// to resolve what looks like an IP address and to look the text up as a
// package. A combobox: arrows move, Enter opens, Escape closes.
import { forwardRef, useEffect, useImperativeHandle, useRef, useState } from 'react';
import { scalarText } from '../format';
import { typeLabel, type CIType } from '../schema';
import { resolveHref } from '../ipam/model';
import { ctxHref, scopeText, type Context } from '../contexts/model';
import type { CI } from '../ci/model';
import { allCIs, allContexts, allTypes, type Snapshot } from './data';
import { icons } from './icons';

const IP_RE = /^(\d{1,3}\.){3}\d{1,3}$|^[0-9a-f]*:[0-9a-f:.]*:[0-9a-f:.]*$/i;
const SEARCH_CIS = 8;

export interface Hit {
  group: string;
  label: string;
  sub?: string;
  href: string;
}

// haystackOf is the text a CI is searched by: name, owner, tags, id and
// every attribute key and value.
function haystackOf(c: CI): string {
  const parts: string[] = [c.name, c.owner || '', c.id, c.type, ...(c.tags || [])];
  for (const [k, st] of Object.entries(c.attributes || {})) {
    parts.push(k);
    for (const v of [st.intended, st.observed, ...(st.other_sources || [])]) if (v) parts.push(scalarText(v.value));
  }
  return parts.join('\n').toLowerCase();
}

function short(v: unknown, n: number): string {
  const s = scalarText(v);
  return s.length > n ? s.slice(0, n - 1) + '…' : s;
}

// matchedIn says where a CI matched, when it was not in its name.
function matchedIn(c: CI, needle: string): string {
  if ((c.owner || '').toLowerCase().includes(needle)) return 'owner ' + c.owner;
  const tag = (c.tags || []).find((t) => t.toLowerCase().includes(needle));
  if (tag) return 'tag ' + tag;
  for (const [k, st] of Object.entries(c.attributes || {})) {
    for (const v of [st.observed, st.intended, ...(st.other_sources || [])]) {
      if (v && scalarText(v.value).toLowerCase().includes(needle)) return k + ': ' + short(v.value, 60);
    }
  }
  return '';
}

function ciListHash(q: string): string {
  return '#/cis?' + new URLSearchParams({ q });
}

// searchHits ranks what q finds: an exact name, then a name that starts
// with it, then one that contains it, then any other value; retired CIs
// after the rest.
export function searchHits(q: string, all: Snapshot, types: CIType[], contexts: Context[]): Hit[] {
  const needle = q.toLowerCase();
  const items: Hit[] = [];
  if (IP_RE.test(q)) items.push({ group: 'IPAM', label: 'Resolve ' + q, sub: 'prefix, VLAN, record and the CIs that have it', href: resolveHref(q) });

  if (!all.hay) all.hay = new Map(all.cis.map((c) => [c.id, haystackOf(c)]));
  const hits: { c: CI; rank: number; order: number }[] = [];
  for (const c of all.cis) {
    const name = c.name.toLowerCase();
    let rank: number;
    if (name === needle) rank = 0;
    else if (name.startsWith(needle)) rank = 1;
    else if (name.includes(needle)) rank = 2;
    else if (all.hay.get(c.id)!.includes(needle)) rank = 3;
    else continue;
    hits.push({ c, rank, order: rank + (c.status === 'retired' ? 4 : 0) });
  }
  hits.sort((x, y) => x.order - y.order || x.c.name.localeCompare(y.c.name, undefined, { numeric: true }));
  for (const { c, rank } of hits.slice(0, SEARCH_CIS)) {
    const where = rank === 3 ? matchedIn(c, needle) : '';
    items.push({
      group: 'CIs', label: c.name, href: '#/cis/' + c.id,
      sub: c.type + ' · ' + c.status + ((c.drift || []).length ? ' · ' + c.drift!.length + ' drift' : '') + (where ? ' · ' + where : ''),
    });
  }
  if (hits.length > SEARCH_CIS) items.push({ group: 'CIs', label: 'All ' + hits.length + ' matching CIs', href: ciListHash(q) });
  for (const t of types.filter((x) => (x.name + ' ' + (x.display_name || '')).toLowerCase().includes(needle)).slice(0, 4)) {
    items.push({ group: 'Types', label: typeLabel(t), sub: 'list its CIs', href: '#/cis?type=' + encodeURIComponent(t.name) });
  }
  for (const c of contexts.filter((x) => x.name.toLowerCase().includes(needle)).slice(0, 4)) {
    items.push({ group: 'Config contexts', label: c.name, sub: scopeText(c), href: ctxHref(c.name) });
  }
  items.push({ group: 'Packages', label: 'Packages starting with ' + q, sub: 'which CIs have them installed', href: '#/packages?' + new URLSearchParams({ name: q }) });
  return items;
}

export interface SearchHandle {
  focus(): void;
}

export const Search = forwardRef<SearchHandle, { go(hash: string): void }>(function Search({ go }, ref) {
  const input = useRef<HTMLInputElement>(null);
  const wrap = useRef<HTMLDivElement>(null);
  const [text, setText] = useState('');
  const [hits, setHits] = useState<Hit[] | null>(null); // null: closed
  const [active, setActive] = useState(0);
  const forText = useRef<string | null>(null); // the text the listed hits are for
  const gen = useRef(0);

  useImperativeHandle(ref, () => ({
    focus() {
      input.current?.focus();
      input.current?.select();
    },
  }));

  const close = () => {
    gen.current++;
    forText.current = null;
    setHits(null);
  };

  const run = async (q: string): Promise<Hit[] | null> => {
    q = q.trim();
    if (!q) {
      close();
      return null;
    }
    const mine = ++gen.current;
    let found: Hit[];
    try {
      const [all, types, contexts] = await Promise.all([allCIs(), allTypes(), allContexts().catch(() => [] as Context[])]);
      found = searchHits(q, all, types, contexts);
    } catch {
      return null;
    }
    if (mine !== gen.current) return null;
    forText.current = q;
    setHits(found);
    setActive(0);
    return found;
  };

  useEffect(() => {
    if (!text.trim()) {
      close();
      return;
    }
    const t = setTimeout(() => { void run(text); }, 80);
    return () => clearTimeout(t);
  }, [text]);

  useEffect(() => {
    document.getElementById('gopt-' + active)?.scrollIntoView?.({ block: 'nearest' });
  }, [active, hits]);

  const open = (h: Hit) => {
    close();
    setText('');
    input.current?.blur();
    go(h.href);
  };

  const onKeyDown = async (ev: React.KeyboardEvent<HTMLInputElement>) => {
    if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
      if (!hits?.length) return;
      ev.preventDefault();
      const d = ev.key === 'ArrowDown' ? 1 : -1;
      setActive((a) => (a + d + hits.length) % hits.length);
    } else if (ev.key === 'Enter') {
      ev.preventDefault();
      // Typed and pressed Enter before the results were drawn: search now.
      let list = hits;
      let i = active;
      if (forText.current !== text.trim()) {
        list = await run(text);
        i = 0;
      }
      const h = list?.[i];
      if (h) open(h);
    } else if (ev.key === 'Escape') {
      if (hits) close();
      else {
        setText('');
        input.current?.blur();
      }
    }
  };

  let group = '';
  return (
    <div className="gsearch" role="search" ref={wrap}
      onBlur={(ev) => { if (!wrap.current?.contains(ev.relatedTarget as Node | null)) close(); }}>
      <span className="gsearch-icon">{icons.search}</span>
      <input ref={input} id="gsearch" type="search" role="combobox" aria-expanded={hits ? 'true' : 'false'} aria-controls="gresults"
        aria-autocomplete="list" aria-label="Search CIs, addresses, packages and config contexts"
        aria-activedescendant={hits && hits.length ? 'gopt-' + active : undefined}
        placeholder="Search CIs, addresses, packages" autoComplete="off" spellCheck={false}
        value={text} onChange={(e) => setText(e.target.value)} onKeyDown={onKeyDown}
        onFocus={() => { if (text.trim() && !hits) void run(text); }} />
      <kbd aria-hidden="true" title="Press / to search">/</kbd>
      {/* Keep the focus in the box while a result is clicked, so the click lands. */}
      <div id="gresults" role="listbox" aria-label="Search results" hidden={!hits} onMouseDown={(e) => e.preventDefault()}>
        {(hits || []).map((h, i) => {
          const head = h.group !== group ? (group = h.group) : null;
          return (
            <div key={i} role="presentation">
              {head ? <div className="g-group" role="presentation">{head}</div> : null}
              <a id={'gopt-' + i} className={'g-opt' + (i === active ? ' active' : '')} role="option" aria-selected={i === active}
                href={h.href} tabIndex={-1} onClick={(e) => { e.preventDefault(); open(h); }}>
                <span className="g-label">{h.label}</span>
                {h.sub ? <span className="g-sub">{h.sub}</span> : null}
              </a>
            </div>
          );
        })}
      </div>
    </div>
  );
});
