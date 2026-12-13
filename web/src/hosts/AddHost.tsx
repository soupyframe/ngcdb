// SPDX-License-Identifier: AGPL-3.0-only

// Add a host (#/hosts/new): how do I get ngcdb-agent onto a host? Makes an
// enrolment token, shows the commands that install and enrol the agent with
// it, then the hosts that did. The token is kept in this component only,
// never in the URL or storage, as on the Tokens page.
import { useEffect, useRef, useState, type FormEvent } from 'react';
import type { Host } from '../host';
import type { Me } from '../account/model';
import { problemsOfError } from '../ciform/fields';
import { Time, scalarText } from '../format';
import { TextField, useProblems, useTitle } from '../ipam/form';
import { schemaOf, typeLabel, type CIType } from '../schema';
import { DAY, EXPIRY, UI_SOURCE, type Token } from '../tokens/model';
import { Card, Crumbs, Empty, ErrorBox, Head, Tabs } from '../ui/parts';
import { ansibleVars, linuxScript, serverURL, windowsScript, type AgentBuilds } from './script';

type Created = Token & { secret: string };
interface Run { id: string; status: string; scope: unknown; started_at: string; error?: string }

const SOURCE = 'agent'; // the source ngcdb-agent reports under
const KEYS = new Set(['name', 'url', 'types', 'expires_at']);
const LIFETIMES = EXPIRY.filter(([d]) => d >= 1 && d <= 30);
const POLL_MS = 10000;
const NO_BUILDS: AgentBuilds = { version: '', builds: [] };

// hostTypes are the types an agent's items have, going by the schema: the
// hosts, and what is found by an address on one (its ports).
export function hostTypes(types: CIType[]): string[] {
  return types
    .filter((t) => schemaOf(t)['x-ngcdb-inventory'] === true || typeof schemaOf(t)['x-ngcdb-address-via'] === 'string')
    .map((t) => t.name);
}

// tokenName is a name nobody else is likely to have taken: enrol-20261125-0905.
export function tokenName(now: Date): string {
  const p = (n: number) => String(n).padStart(2, '0');
  return 'enrol-' + now.getFullYear() + p(now.getMonth() + 1) + p(now.getDate()) + '-' + p(now.getHours()) + p(now.getMinutes());
}

interface Loaded { types: CIType[]; agent: AgentBuilds }

export function AddHostPage({ host }: { host: Host }) {
  const [data, setData] = useState<Loaded | null>(null);
  const [denied, setDenied] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [made, setMade] = useState<{ tok: Created; url: string } | null>(null);
  useTitle('Add a host');

  useEffect(() => {
    host.api<Me>('/me').then((me) => {
      if (!me.scopes?.includes('admin')) {
        setDenied(true);
        return undefined;
      }
      // An older server, or one without builds, leaves copying the binary.
      return Promise.all([host.api<CIType[]>('/types'), host.api<AgentBuilds>('/agent').catch(() => NO_BUILDS)])
        .then(([types, agent]) => setData({ types, agent }));
    }).catch(setError);
  }, [host]);

  if (error) return <ErrorBox error={error} />;
  if (denied) {
    return (
      <div className="r-page r-ipam-form">
        <Head title="Add a host" />
        <p>Adding a host makes an enrolment token, which needs the administrator role or an admin token. Ask an administrator to add it, or to give you the commands.</p>
      </div>
    );
  }
  if (!data) return <p className="loading" role="status">Loading…</p>;
  return made ? <Commands host={host} made={made} agent={data.agent} /> : <Form host={host} types={data.types} onMade={setMade} />;
}

function Form({ host, types, onMade }: { host: Host; types: CIType[]; onMade(m: { tok: Created; url: string }): void }) {
  const [url, setURL] = useState(location.origin);
  const [days, setDays] = useState(1);
  const [name, setName] = useState(() => tokenName(new Date()));
  const [picked, setPicked] = useState<string[]>(() => hostTypes(types));
  const [busy, setBusy] = useState(false);
  const pr = useProblems(KEYS);

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    pr.clear();
    const base = serverURL(url);
    const problems: string[] = [];
    if (!base) problems.push('url: write it as https://ngcdb.example.com, with no path');
    if (!name.trim()) problems.push('name: required');
    if (!picked.length) problems.push('types: pick at least one');
    if (problems.length) {
      pr.show('Fix these first:', problems);
      return;
    }
    setBusy(true);
    try {
      const tok = await host.api<Created>('/tokens', {
        method: 'POST',
        body: {
          name: name.trim(), scopes: ['enrol'], grant: { source: SOURCE, types: picked },
          expires_at: new Date(Date.now() + days * DAY).toISOString(), source: UI_SOURCE,
        },
      });
      onMade({ tok, url: base! });
    } catch (e) {
      setBusy(false);
      pr.show('Not created:', problemsOfError(e).map((x) => (/already exists/.test(x) ? 'name: in use by another token' : x)));
    }
  };

  const plain = serverURL(url)?.startsWith('http:');
  const optionError = pr.err('name') || pr.err('types');
  return (
    <div className="r-page r-ipam-form">
      <Crumbs trail={[['CIs', '#/cis'], ['Add a host', null]]} />
      <Head title="Add a host" sub="Install ngcdb-agent on one or more hosts" />
      <form className="r-form" noValidate onSubmit={submit}>
        {pr.summaryBox}
        {types.length && !hostTypes(types).length ? (
          <div className="notice">No CI type here is marked as a host (<code>x-ngcdb-inventory</code>). Pick the types the agent may send under Options.</div>
        ) : null}
        <Card title="Enrolment">
          <p>
            Each host trades an enrolment token for a token of its own, which can only send that host&apos;s data.
            The enrolment token can add hosts but not read anything or replace a host, and it expires.
          </p>
          <div className="form-grid">
            <TextField id="ah-url" label="Server address" value={url} onChange={(v) => { setURL(v); pr.clearKey('url'); }} error={pr.err('url')} mono
              help={plain ? 'This is not https: the tokens, and the agent itself, cross the network unprotected.' : 'Where the hosts reach this server.'} />
            <div className="field form-field">
              <label htmlFor="ah-days">Expires after</label>
              <select id="ah-days" value={days} aria-describedby="ah-days-help" onChange={(e) => setDays(Number(e.target.value))}>
                {LIFETIMES.map(([d, label]) => <option key={d} value={d}>{label}</option>)}
              </select>
              <div id="ah-days-help" className="help">Hosts already enrolled keep working after it.</div>
            </div>
          </div>
          <details open={optionError ? true : undefined}>
            <summary>Options</summary>
            <div className="form-grid">
              <TextField id="ah-name" label="Token name" value={name} onChange={(v) => { setName(v); pr.clearKey('name'); }} error={pr.err('name')} mono
                help="The change log shows it." />
              <fieldset className="field form-field wide r-token-types" aria-describedby={pr.err('types') ? 'ah-types-err' : undefined}>
                <legend>Types the agents may send</legend>
                <div className="r-token-type-list">
                  {types.map((t) => (
                    <label key={t.name}>
                      <input type="checkbox" checked={picked.includes(t.name)} onChange={(e) => {
                        setPicked(e.target.checked ? [...picked, t.name] : picked.filter((x) => x !== t.name));
                        pr.clearKey('types');
                      }} />{' '}{typeLabel(t)}
                    </label>
                  ))}
                </div>
                {!types.length ? <div className="help">No CI types on this server yet: apply a schema pack on the Types page first.</div> : null}
                {pr.err('types') ? <div id="ah-types-err" className="field-error">{pr.err('types')}</div> : null}
              </fieldset>
            </div>
          </details>
        </Card>
        <div className="form-actions">
          <button type="submit" className="btn btn-primary" disabled={busy || !types.length}>{busy ? 'Creating…' : 'Show the install commands'}</button>
          <a className="btn" href="#/cis">Cancel</a>
        </div>
      </form>
    </div>
  );
}

type OS = 'linux' | 'windows' | 'ansible';
const HOW: Record<OS, string> = {
  linux: 'Paste into a shell on the host. Run as root without sudo: drop the word sudo. It needs systemd and curl.',
  windows: 'Paste into PowerShell opened as administrator on the host.',
  ansible: 'Variables for the role ngcdb.cmdb.agent, which installs many hosts at once from release files on the controller.',
};

function Commands({ host, made, agent }: { host: Host; made: { tok: Created; url: string }; agent: AgentBuilds }) {
  const { tok, url } = made;
  const [os, setOS] = useState<OS>('linux');
  const [revoked, setRevoked] = useState(false);
  const [busy, setBusy] = useState(false);
  const install = { url, token: tok.secret, builds: agent.builds };
  const text = os === 'linux' ? linuxScript(install) : os === 'windows' ? windowsScript(install) : ansibleVars(install, agent.version);
  const fetches = os !== 'ansible' && agent.builds.some((b) => b.os === os);

  const revoke = async () => {
    const ok = await host.ask({
      title: 'Revoke the enrolment token?',
      body: 'No more hosts can be added with these commands. Hosts already enrolled keep working.',
      confirmLabel: 'Revoke token',
      danger: true,
    });
    if (!ok) return;
    setBusy(true);
    try {
      await host.api('/tokens/' + tok.id + '?source=' + UI_SOURCE, { method: 'DELETE' });
      setRevoked(true);
    } catch (e) {
      await host.ask({ title: 'Could not revoke the token', body: (e as Error).message, confirmLabel: '' });
    }
    setBusy(false);
  };

  return (
    <div className="r-page r-ipam-form r-add-host">
      <Crumbs trail={[['CIs', '#/cis'], ['Add a host', null]]} />
      <Head
        title="Add a host"
        sub={revoked ? 'The enrolment token is revoked' : <>The enrolment token <span className="mono">{tok.name}</span> works until <Time iso={tok.expires_at} /></>}
        danger={revoked ? undefined : <button type="button" className="btn btn-danger" disabled={busy} onClick={revoke}>Revoke the token</button>}
      />
      {revoked ? null : (
        <Card title="Run this on each host">
          <p>These hold the enrolment token and are shown this once: leaving the page loses them, and you would make a new token.</p>
          <Tabs<OS> label="How to install" value={os} onChange={setOS} tabs={[
            { id: 'linux', label: 'Linux' }, { id: 'windows', label: 'Windows' }, { id: 'ansible', label: 'Ansible' },
          ]} />
          <div role="tabpanel" id={'panel-' + os} aria-labelledby={'tab-' + os}>
            <p className="muted">
              {HOW[os]}{' '}
              {os === 'ansible' ? null : fetches
                ? 'The agent (' + agent.version + ') comes from this server. An enrolled host keeps its enrolment and is updated.'
                : 'This server holds no agent build for it, so copy the binary from the release to the host first.'}
            </p>
            <CopyText key={os} text={text} />
          </div>
        </Card>
      )}
      <Enrolled host={host} since={tok.created_at} />
    </div>
  );
}

function CopyText({ text }: { text: string }) {
  const [said, setSaid] = useState('');
  const pre = useRef<HTMLPreElement>(null);
  const copy = () => {
    const manual = () => {
      if (pre.current) window.getSelection()?.selectAllChildren(pre.current);
      setSaid('Press Ctrl+C to copy.');
    };
    // The browser has no clipboard on plain HTTP (no TLS proxy in front).
    if (!navigator.clipboard) manual();
    else navigator.clipboard.writeText(text).then(() => setSaid('Copied.'), manual);
  };
  return (
    <>
      <pre ref={pre} className="json r-script" tabIndex={0}>{text}</pre>
      <div className="r-actions">
        <button type="button" className="btn btn-primary" onClick={copy}>Copy</button>
        <span className="muted" role="status">{said}</span>
      </div>
    </>
  );
}

interface Row { host: string; at: string; run: Run | null }

// Enrolled lists the hosts that enrolled since the token was made, with each
// one's latest run. It asks again every POLL_MS while the page is in view.
function Enrolled({ host, since }: { host: Host; since: string }) {
  const [rows, setRows] = useState<Row[] | null>(null);
  const [error, setError] = useState('');
  const reported = useRef(new Set<string>());

  useEffect(() => {
    let live = true;
    const load = async () => {
      if (document.visibilityState !== 'visible') return;
      try {
        const [tokens, runs] = await Promise.all([
          host.api<Token[]>('/tokens'), host.api<Run[]>('/ingest-runs?limit=200&source=' + SOURCE),
        ]);
        if (!live) return;
        const next = enrolledSince(tokens, runs, since);
        setRows(next);
        setError('');
        // A host's first run made its CI: the menu and the search see it.
        const fresh = next.filter((r) => r.run && r.run.status !== 'running' && !reported.current.has(r.host));
        for (const r of fresh) reported.current.add(r.host);
        if (fresh.length) host.changed();
      } catch (e) {
        if (live) setError((e as Error).message);
      }
    };
    load();
    const timer = window.setInterval(load, POLL_MS);
    document.addEventListener('visibilitychange', load);
    return () => {
      live = false;
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', load);
    };
  }, [host, since]);

  return (
    <Card title="Hosts enrolled since" count={rows?.length}>
      {error ? <div className="error-box" role="alert">Could not check: {error}</div> : null}
      <div role="status">
        {!rows ? null : !rows.length ? <Empty>None yet. This list checks every {POLL_MS / 1000} seconds.</Empty> : (
          <ul className="pv-list">
            {rows.map((r) => (
              <li key={r.host}>
                <span className="mono">{r.host}</span>{' '}
                {r.run ? (
                  <>
                    <span className={'badge run-' + r.run.status}>{r.run.status}</span>{' '}
                    <a href={'#/cis?q=' + encodeURIComponent(r.host)}>Find its CI</a>{' · '}
                    <a href={'#/ingest?sel=' + r.run.id + '&q=' + encodeURIComponent(r.host)}>Its run</a>
                    {r.run.error ? <div className="sub">{r.run.error}</div> : null}
                  </>
                ) : <span className="muted">enrolled <Time iso={r.at} rel />, waiting for its first report</span>}
              </li>
            ))}
          </ul>
        )}
      </div>
    </Card>
  );
}

// enrolledSince are the hosts' own tokens made since then, newest first, each
// with the newest run that host sent after enrolling.
export function enrolledSince(tokens: Token[], runs: Run[], since: string): Row[] {
  const t0 = Date.parse(since);
  return tokens
    .filter((t) => t.scopes.includes('ingest') && t.grant?.source === SOURCE && t.grant.scope?.host && Date.parse(t.created_at) >= t0)
    .sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at))
    .map((t) => {
      const name = t.grant!.scope!.host;
      const run = runs.find((r) => {
        const scope = r.scope as Record<string, unknown> | null;
        return !!scope && typeof scope === 'object' && scalarText(scope.host) === name && Date.parse(r.started_at) >= Date.parse(t.created_at);
      });
      return { host: name, at: t.created_at, run: run || null };
    });
}
