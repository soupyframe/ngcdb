// SPDX-License-Identifier: AGPL-3.0-only

// The config contexts list (#/contexts?q=&sel=): which variables apply to
// which CIs, in the order they merge? Every context, in merge order, with
// a preview of the selected one.
import { useEffect, useMemo, useState } from 'react';
import { Explorer } from '../Explorer';
import { Time, plural } from '../format';
import { replaceParams, type Host } from '../host';
import { Empty, ErrorBox, Head } from '../ui/parts';
import { SCOPE_HELP, SCOPE_KINDS, ctxHref, scopeText, varKeys, type Context } from './model';
import { Scope, useCINames } from './Scope';

// mergeOrder sorts as the server merges: scope kind (broad → specific),
// then weight (lower first, so the higher one wins), then name.
function mergeOrder(a: Context, b: Context): number {
  return SCOPE_KINDS.indexOf(a.scope_kind) - SCOPE_KINDS.indexOf(b.scope_kind) || a.weight - b.weight || a.name.localeCompare(b.name);
}

export function Contexts({ host }: { host: Host }) {
  const [contexts, setContexts] = useState<Context[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [text, setText] = useState(() => host.query.get('q') || '');
  const [needle, setNeedle] = useState(text.trim().toLowerCase());
  const names = useCINames(host, contexts);

  useEffect(() => {
    document.title = 'Config contexts · ngcdb';
    host.api<Context[]>('/config-contexts').then((cs) => setContexts([...cs].sort(mergeOrder))).catch(setError);
  }, [host]);
  useEffect(() => {
    if (contexts) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
  }, [contexts]);
  useEffect(() => {
    const t = setTimeout(() => {
      setNeedle(text.trim().toLowerCase());
      replaceParams({ q: text.trim() });
    }, 120);
    return () => clearTimeout(t);
  }, [text]);

  const shown = useMemo(() => {
    const list = contexts || [];
    if (!needle) return list;
    return list.filter((c) => {
      const ci = c.scope_kind === 'instance' ? names.get(c.scope_value.toLowerCase())?.name || '' : '';
      return [c.name, c.description || '', scopeText(c), ci, JSON.stringify(c.data)].join('\n').toLowerCase().includes(needle);
    });
  }, [contexts, needle, names]);

  if (error) return <ErrorBox error={error} />;
  if (!contexts) return <p className="loading" role="status">Loading config contexts…</p>;

  const count = needle
    ? `${shown.length} of ${contexts.length} contexts match`
    : `${contexts.length} ${plural(contexts.length, 'context', 'contexts')}`;
  return (
    <div className="r-page r-cis">
      <Head
        title="Config contexts"
        sub={<span title={'Scope kinds, broad to specific: ' + SCOPE_KINDS.join(' → ')}>In merge order: scope (broad to specific), weight, name; a CI's intended values apply last</span>}
        primary={<a className="btn btn-primary" href="#/contexts/new">New context</a>}
      />
      {contexts.length === 0 ? (
        <Empty>No config contexts yet. Keep them as YAML in Git and apply them with <code>ngcdbctl context apply &lt;dir&gt;</code>, or create one here.</Empty>
      ) : (
        <>
          <div className="filters" role="search">
            <div className="field grow">
              <label htmlFor="ctx-q">Filter</label>
              <input id="ctx-q" type="search" placeholder="Name, scope, variable or value" autoComplete="off" value={text}
                aria-describedby="list-count" onChange={(e) => setText(e.target.value)} />
            </div>
          </div>
          <p className="muted" role="status" id="list-count">{count}</p>
          <Explorer
            host={host}
            caption="Config contexts in merge order"
            rows={shown}
            rowKey={(c) => c.name}
            href={(c) => ctxHref(c.name)}
            selected={host.query.get('sel') || ''}
            columns={[
              { label: 'Name', cell: (c) => <><a className="mono" href={ctxHref(c.name)}>{c.name}</a>{c.description ? <div className="sub">{c.description}</div> : null}</> },
              { label: 'Scope', cell: (c) => <Scope c={c} names={names} /> },
              { label: 'Weight', num: true, cell: (c) => String(c.weight) },
              { label: 'Variables', num: true, cell: (c) => String(varKeys(c.data).length) },
              { label: 'Updated', cell: (c) => <Time iso={c.updated_at} rel /> },
            ]}
            preview={(c) => (
              <div className="r-pv">
                <h2 className="r-pv-name mono">{c.name}</h2>
                <div className="r-pv-sub"><Scope c={c} names={names} /><span>weight {c.weight}</span></div>
                <div className="r-pv-actions">
                  <a className="btn btn-primary btn-small" href={ctxHref(c.name)}>Open</a>
                  <a className="btn btn-small" href={ctxHref(c.name) + '/edit'}>Edit</a>
                </div>
                {c.description ? <p>{c.description}</p> : null}
                <p className="r-quiet">{SCOPE_HELP[c.scope_kind] || ''}</p>
                <h3 className="r-pv-h">Variables</h3>
                {varKeys(c.data).length ? <ul className="chips">{varKeys(c.data).map((k) => <li key={k} className="mono">{k}</li>)}</ul> : <p className="r-empty">None.</p>}
                <details className="r-raw">
                  <summary>Raw</summary>
                  <pre className="json">{JSON.stringify(c.data, null, 2)}</pre>
                </details>
              </div>
            )}
          />
        </>
      )}
    </div>
  );
}
