// SPDX-License-Identifier: AGPL-3.0-only

// CIPicker is a search box over every CI (name, type, owner) that offers
// up to MAX matches; Enter or a click picks one. Retired CIs and those
// already picked are left out.
import { useId, useMemo, useState } from 'react';
import type { CI } from '../impact';

const MAX = 12;

export function CIPicker({ cis, exclude, onPick, label }: {
  cis: CI[] | null;
  exclude: Set<string>;
  onPick(ci: CI): void;
  label: string;
}) {
  const id = useId();
  const [text, setText] = useState('');
  const [open, setOpen] = useState(false);
  const [active, setActive] = useState(0);

  const matches = useMemo(() => {
    const needle = text.trim().toLowerCase();
    if (!needle || !cis) return [];
    const out: CI[] = [];
    // An exact name first, then names that start with what was typed.
    for (const pass of [-1, 0, 1]) {
      for (const c of cis) {
        if (out.length >= MAX) break;
        if (c.status === 'retired' || exclude.has(c.id) || out.includes(c)) continue;
        const name = c.name.toLowerCase();
        const hit = pass === -1 ? name === needle : pass === 0 ? name.startsWith(needle)
          : name.includes(needle) || c.type.toLowerCase().includes(needle) || (c.owner || '').toLowerCase().includes(needle);
        if (hit) out.push(c);
      }
    }
    return out;
  }, [cis, exclude, text]);

  const pick = (c: CI | undefined) => {
    if (!c) return;
    onPick(c);
    setText('');
    setActive(0);
  };

  const listId = id + '-list';
  const shown = open && matches.length > 0;
  return (
    <div className="field whatif-picker">
      <label htmlFor={id}>{label}</label>
      <input
        id={id}
        type="search"
        role="combobox"
        aria-expanded={shown}
        aria-controls={listId}
        aria-autocomplete="list"
        aria-activedescendant={shown ? `${id}-opt-${active}` : undefined}
        autoComplete="off"
        spellCheck={false}
        placeholder={cis ? 'Type a CI name, type or owner' : 'Loading CIs…'}
        disabled={!cis}
        value={text}
        onChange={(e) => { setText(e.target.value); setActive(0); setOpen(true); }}
        onFocus={() => setOpen(true)}
        onBlur={() => setTimeout(() => setOpen(false), 150)}
        onKeyDown={(e) => {
          if (e.key === 'ArrowDown') { e.preventDefault(); setActive((a) => Math.min(matches.length - 1, a + 1)); }
          else if (e.key === 'ArrowUp') { e.preventDefault(); setActive((a) => Math.max(0, a - 1)); }
          else if (e.key === 'Enter') { e.preventDefault(); pick(matches[active]); }
          else if (e.key === 'Escape') { setOpen(false); }
        }}
      />
      <ul id={listId} role="listbox" className="whatif-options" hidden={!shown}>
        {matches.map((c, i) => (
          <li
            key={c.id}
            id={`${id}-opt-${i}`}
            role="option"
            aria-selected={i === active}
            className={i === active ? 'is-active' : undefined}
            onMouseDown={(e) => { e.preventDefault(); pick(c); }}
            onMouseEnter={() => setActive(i)}
          >
            <span>{c.name}</span> <span className="muted">{c.type}</span>
            {c.status !== 'active' ? <> <span className={'badge status-' + c.status}>{c.status}</span></> : null}
          </li>
        ))}
      </ul>
      {text.trim() && cis && !matches.length ? <p className="muted help">No CI matches.</p> : null}
    </div>
  );
}
