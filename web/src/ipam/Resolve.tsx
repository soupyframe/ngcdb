// SPDX-License-Identifier: AGPL-3.0-only

// Resolve (#/ipam/resolve?ip=): what does ngcdb know about this address?
// The CIs that hold it in an attribute or a record, its address record,
// and the prefixes (most specific first) and VLAN it sits in.
import { useEffect, useRef, useState } from 'react';
import type { Host } from '../host';
import { ErrorBox, Head } from '../ui/parts';
import { resolveHref, type Resolved } from './model';
import { ResolveView, resolvePath, useLoad, useNames } from './parts';

export function Resolve({ host }: { host: Host }) {
  const ip = (host.query.get('ip') || '').trim();
  const [text, setText] = useState(ip);
  const input = useRef<HTMLInputElement>(null);
  const names = useNames(host);
  const { data, error } = useLoad(() => (ip ? host.api<Resolved>(resolvePath(ip)) : Promise.resolve(null)), ip);

  useEffect(() => {
    document.title = (ip ? ip + ' · ' : '') + 'Resolve an address · ngcdb';
    if (!ip) input.current?.focus();
    else (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
  }, [ip]);

  return (
    <div className="r-page r-ipam">
      <Head title={ip || 'Resolve an address'} sub={ip ? 'IP address' : 'Its prefixes and VLAN, its record, and every CI that has it in an attribute.'} />
      <form className="filters" role="search" onSubmit={(e) => {
        e.preventDefault();
        if (text.trim()) location.hash = resolveHref(text.trim());
      }}>
        <div className="field grow">
          <label htmlFor="resolve-ip">IPv4 or IPv6 address</label>
          <input id="resolve-ip" ref={input} type="text" className="mono" placeholder="192.0.2.10" autoComplete="off" spellCheck={false}
            value={text} onChange={(e) => setText(e.target.value)} />
        </div>
        <div className="field">
          <span className="label" aria-hidden="true">&nbsp;</span>
          <button type="submit" className="btn btn-primary">Resolve</button>
        </div>
      </form>
      {!ip ? null : error ? (
        <ErrorBox error={{ message: 'Could not resolve ' + ip + ': ' + ((error as Error).message || String(error)), details: (error as { details?: string[] }).details }} />
      ) : !data ? (
        <p className="loading" role="status">Resolving {ip}…</p>
      ) : (
        <section className="r-card r-pv">
          <ResolveView host={host} res={data} names={names} />
        </section>
      )}
    </div>
  );
}
