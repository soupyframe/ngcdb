// SPDX-License-Identifier: AGPL-3.0-only

// One config context (#/contexts/<name>[?ci=<id>]): what does it set, for
// which CIs, and what does a given CI end up with? Its scope and weight,
// its variables, the rendered config of a chosen CI (its own CI for an
// instance scope) with the rows this context set marked, then its history.
import { useEffect, useState } from 'react';
import { Time } from '../format';
import { replaceParams, type Host } from '../host';
import type { Change } from '../ci/model';
import { Card, Crumbs, ErrorBox, Facts, Head } from '../ui/parts';
import { SCOPE_HELP, WEIGHT_HELP, ctxHref, varKeys, type Context } from './model';
import { Scope, useCINames } from './Scope';
import { Variables } from './Variables';
import { CIChoice, Rendered } from './Rendered';
import { History } from './History';

const HISTORY_LIMIT = 200;
const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export function ContextDetail({ host }: { host: Host }) {
  const name = host.id;
  const [c, setC] = useState<Context | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [hist, setHist] = useState<Change[] | null>(null);
  const [histError, setHistError] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const [delError, setDelError] = useState<unknown>(null);
  const asked = host.query.get('ci') || '';
  const [ciId, setCiId] = useState(UUID_RE.test(asked) ? asked.toLowerCase() : '');
  const names = useCINames(host, c ? [c] : null);

  useEffect(() => {
    const path = '/config-contexts/' + encodeURIComponent(name);
    host.api<Context>(path).then((cc) => {
      setC(cc);
      document.title = cc.name + ' · Config contexts · ngcdb';
      // The CI to render: ?ci=, else the context's own CI for an instance scope.
      setCiId((cur) => cur || (cc.scope_kind === 'instance' ? cc.scope_value.toLowerCase() : ''));
    }).catch(setError);
    host.api<Change[]>(path + '/history?limit=' + HISTORY_LIMIT).then(setHist).catch(setHistError);
  }, [host, name]);
  useEffect(() => { if (c) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true }); }, [c]);

  if (error) return <div className="r-page"><Crumbs trail={[['Config contexts', '#/contexts'], [name, null]]} /><ErrorBox error={error} /></div>;
  if (!c) return <p className="loading" role="status">Loading config context {name}…</p>;

  const choose = (id: string) => {
    setCiId(id);
    replaceParams({ ci: id });
  };
  const remove = async () => {
    const ok = await host.ask({
      title: 'Delete config context ' + c.name + '?',
      danger: true,
      confirmLabel: 'Delete context',
      body: 'CIs it applies to lose its variables at once (including in the Ansible inventory). The change log keeps its last definition.',
    });
    if (!ok) return;
    setBusy(true);
    setDelError(null);
    try {
      await host.api('/config-contexts/' + encodeURIComponent(c.name) + '?source=ui', { method: 'DELETE' });
      host.changed();
      host.go('#/contexts', 'Deleted config context ' + c.name + '.');
    } catch (e) {
      setBusy(false);
      setDelError(e);
    }
  };
  const vars = varKeys(c.data);

  return (
    <div className="r-page">
      <Crumbs trail={[['Config contexts', '#/contexts'], [c.name, null]]} />
      <Head
        title={c.name}
        sub={<>Config context{c.description ? ' · ' + c.description : ''}</>}
        primary={<a className="btn btn-primary" href={ctxHref(c.name) + '/edit'}>Edit</a>}
        danger={<button type="button" className="btn btn-danger-quiet" disabled={busy} onClick={remove}>{busy ? 'Deleting…' : 'Delete'}</button>}
      />
      {delError ? <ErrorBox error={delError} /> : null}
      <Facts facts={[
        { label: 'Scope', value: <Scope c={c} names={names} /> },
        { label: 'Weight', value: String(c.weight) },
        { label: 'Variables', value: String(vars.length) },
        { label: 'Updated', value: <Time iso={c.updated_at} rel /> },
      ]} />
      <p className="r-quiet">{SCOPE_HELP[c.scope_kind]} {WEIGHT_HELP}</p>
      <Card title="Variables" count={vars.length}>
        <Variables data={c.data} />
      </Card>
      <Card title="Rendered config for a CI">
        <CIChoice host={host} chosen={ciId} onChange={choose} label="CI" />
        {ciId ? <Rendered host={host} ciId={ciId} highlight={c.name} /> : <p className="r-quiet">Choose a CI to see everything it gets, and which values this context sets.</p>}
      </Card>
      <History history={hist} error={histError} limit={HISTORY_LIMIT} />
    </div>
  );
}
