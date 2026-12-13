// SPDX-License-Identifier: AGPL-3.0-only

// A context's scope as the pages show it, and the names of the CIs that
// instance-scoped contexts point at (no UUIDs on a page, guide §4).
import { useEffect, useState } from 'react';
import type { Host } from '../host';
import { SCOPE_LABELS, type Context } from './model';

export interface CIName { id: string; name: string; type: string; status: string }

// useCINames looks up the CIs named by instance-scoped contexts: from the
// shell's CI snapshot, then one GET each for any it doesn't hold (up to 100).
export function useCINames(host: Host, contexts: Context[] | null): Map<string, CIName> {
  const [names, setNames] = useState<Map<string, CIName>>(new Map());
  const ids = [...new Set((contexts || []).filter((c) => c.scope_kind === 'instance').map((c) => c.scope_value.toLowerCase()))].sort().join(',');
  useEffect(() => {
    if (!ids) return;
    let live = true;
    (async () => {
      const want = ids.split(',');
      const out = new Map<string, CIName>();
      const all = await host.cis<CIName>().catch(() => ({ cis: [] as CIName[] }));
      for (const c of all.cis) if (want.includes(c.id)) out.set(c.id, c);
      const missing = want.filter((id) => !out.has(id)).slice(0, 100);
      const got = await Promise.all(missing.map((id) => host.api<CIName>('/cis/' + id).catch(() => null)));
      for (const c of got) if (c) out.set(c.id, c);
      if (live) setNames(out);
    })();
    return () => { live = false; };
  }, [host, ids]);
  return names;
}

// Scope is the kind in grey, then what it matches. A badge is a state
// (guide §6), and a scope kind isn't one, so it is plain text.
export function Scope({ c, names }: { c: Context; names: Map<string, CIName> }) {
  const kind = <span className="r-sub" title={'scope_kind: ' + c.scope_kind}>{SCOPE_LABELS[c.scope_kind] || c.scope_kind}</span>;
  if (c.scope_kind === 'global') return kind;
  if (c.scope_kind === 'instance') {
    const ci = names.get(c.scope_value.toLowerCase());
    return (
      <span>
        {kind}{' '}
        {ci ? <a href={'#/cis/' + ci.id}>{ci.name}</a> : <a href={'#/cis/' + c.scope_value} title={c.scope_value}>a CI not found</a>}
        {ci ? <span className="r-sub"> {ci.type}</span> : null}
      </span>
    );
  }
  if (c.scope_kind === 'attribute') return <span>{kind} <span className="mono">{c.scope_key} = {c.scope_value}</span></span>;
  return <span>{kind} <span className="mono">{c.scope_value}</span></span>;
}
