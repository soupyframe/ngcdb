// SPDX-License-Identifier: AGPL-3.0-only

// The new-token form (#/tokens/new): who or what is it for, what may it
// do, and until when? Once created, the page shows the secret, this once:
// it is kept in this component only, never in the URL or storage.
import { useEffect, useRef, useState, type FormEvent } from 'react';
import type { Host } from '../host';
import { problemsOfError } from '../ciform/fields';
import { TextField, useProblems, useTitle } from '../ipam/form';
import { typeLabel, type CIType } from '../schema';
import { Card, Crumbs, Head } from '../ui/parts';
import { ACCESS, DAY, UI_SOURCE, defaultDays, expiryOptions, parseScope, type Access, type Grant, type Token } from './model';

type Created = Token & { secret: string };

const KEYS = new Set(['name', 'source', 'scope', 'types', 'expires_at']);

export function TokenFormPage({ host }: { host: Host }) {
  const [created, setCreated] = useState<Created | null>(null);
  return created ? <Secret tok={created} /> : <Form host={host} onCreated={setCreated} />;
}

function Form({ host, onCreated }: { host: Host; onCreated(t: Created): void }) {
  const [name, setName] = useState('');
  const [access, setAccess] = useState<Access>('read');
  const [days, setDays] = useState(defaultDays('read'));
  const [source, setSource] = useState('');
  const [scope, setScope] = useState('');
  const [types, setTypes] = useState<string[]>([]);
  const [all, setAll] = useState<CIType[] | null>(null);
  const [typesError, setTypesError] = useState('');
  const [busy, setBusy] = useState(false);
  const pr = useProblems(KEYS);
  const set = (k: string, f: (x: string) => void) => (x: string) => { f(x); pr.clearKey(k); };
  useTitle('New token');

  const narrow = access === 'collect' || access === 'ingest' || access === 'enrol' || access === 'report' || access === 'scan';
  const needsTypes = access === 'ingest' || access === 'enrol';
  useEffect(() => {
    if (!needsTypes || all) return;
    host.api<CIType[]>('/types').then(setAll, (e: Error) => setTypesError(e.message));
  }, [host, needsTypes, all]);

  const pick = (a: Access) => {
    setAccess(a);
    setDays(defaultDays(a));
    pr.clear();
  };

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    pr.clear();
    const problems: string[] = [];
    if (!name.trim()) problems.push('name: required');
    const sources = source.split(',').map((s) => s.trim()).filter(Boolean);
    if (narrow && !sources.length) problems.push('source: required');
    const pairs = access === 'ingest' ? parseScope(scope) : {};
    if (!pairs) problems.push('scope: write it as key=value');
    else if (access === 'ingest' && !Object.keys(pairs).length) problems.push('scope: at least one key=value');
    if (needsTypes && !types.length) problems.push('types: pick at least one');
    if (problems.length) {
      pr.show('Fix these before creating it:', problems);
      return;
    }
    let grant: Grant | undefined;
    if (narrow) {
      grant = access === 'collect' ? { source: sources[0] } : { source: source.trim() };
      if (access === 'collect' && sources.length > 1) grant.more_sources = sources.slice(1);
      if (access === 'ingest') grant.scope = pairs!;
      if (needsTypes) grant.types = types;
    }
    setBusy(true);
    try {
      const tok = await host.api<Created>('/tokens', {
        method: 'POST',
        body: {
          name: name.trim(),
          scopes: ACCESS.find((a) => a.id === access)!.scopes,
          ...(grant ? { grant } : {}),
          ...(days ? { expires_at: new Date(Date.now() + days * DAY).toISOString() } : {}),
          source: UI_SOURCE,
        },
      });
      onCreated(tok);
    } catch (e) {
      setBusy(false);
      pr.show('Not created:', problemsOfError(e).map((x) => (/already exists/.test(x)
        ? 'name: in use by a token that isn\'t revoked (an expired one keeps its name until it is revoked)' : x)));
    }
  };

  return (
    <div className="r-page r-ipam-form">
      <Crumbs trail={[['Tokens', '#/tokens'], ['New', null]]} />
      <Head title="New token" />
      <form className="r-form" noValidate onSubmit={submit}>
        {pr.summaryBox}
        <Card title="Token">
          <div className="form-grid">
            <TextField id="tk-name" label="Name" value={name} onChange={set('name', setName)} error={pr.err('name')}
              placeholder="alice" mono help="The person or program using it; the change log shows it." />
            <div className="field form-field">
              <label htmlFor="tk-access">Access</label>
              <select id="tk-access" value={access} aria-describedby="tk-access-help" onChange={(e) => pick(e.target.value as Access)}>
                {ACCESS.map((a) => <option key={a.id} value={a.id}>{a.label}</option>)}
              </select>
              <div id="tk-access-help" className="help">{ACCESS.find((a) => a.id === access)!.help}</div>
            </div>
            <div className="field form-field">
              <label htmlFor="tk-days">Expires after</label>
              <select id="tk-days" value={days} aria-invalid={pr.err('expires_at') ? true : undefined}
                aria-describedby={pr.err('expires_at') ? 'tk-days-err' : !narrow && access !== 'admin' ? 'tk-days-help' : undefined}
                onChange={(e) => { setDays(Number(e.target.value)); pr.clearKey('expires_at'); }}>
                {expiryOptions(access).map(([d, label]) => <option key={d} value={d}>{label}</option>)}
              </select>
              {!narrow && access !== 'admin' ? <div id="tk-days-help" className="help">A person&apos;s token should expire. For a collector, choose the Collector access.</div> : null}
              {pr.err('expires_at') ? <div id="tk-days-err" className="field-error">{pr.err('expires_at')}</div> : null}
            </div>
            {narrow ? (
              <TextField id="tk-source" label={access === 'collect' ? 'Sources' : 'Source'} value={source} onChange={set('source', setSource)} error={pr.err('source')}
                placeholder={access === 'collect' ? 'proxmox, proxmox-backup' : access === 'report' ? 'zabbix' : access === 'scan' ? 'ping' : 'agent'} mono
                help={access === 'collect' ? 'The only sources it may send, comma-separated: azure for collect-azure; proxmox, proxmox-backup for collect-proxmox.' : 'The only source it may send.'} />
            ) : null}
            {access === 'ingest' ? (
              <TextField id="tk-scope" label="Scope" value={scope} onChange={set('scope', setScope)} error={pr.err('scope')}
                placeholder="host=app01" mono help="Exactly the scope it may send: key=value, comma-separated." />
            ) : null}
            {needsTypes ? (
              <fieldset className="field form-field wide r-token-types" aria-describedby={pr.err('types') ? 'tk-types-err' : undefined}>
                <legend>Item types</legend>
                <div className="r-token-type-list">
                  {(all || []).map((t) => (
                    <label key={t.name}>
                      <input type="checkbox" checked={types.includes(t.name)} onChange={(e) => {
                        setTypes(e.target.checked ? [...types, t.name] : types.filter((x) => x !== t.name));
                        pr.clearKey('types');
                      }} />{' '}{typeLabel(t)}
                    </label>
                  ))}
                </div>
                {typesError ? <div className="field-error">Could not load the CI types: {typesError}</div> : null}
                {all && !all.length ? <div className="help">No CI types on this server yet.</div> : null}
                {pr.err('types') ? <div id="tk-types-err" className="field-error">{pr.err('types')}</div> : null}
              </fieldset>
            ) : null}
          </div>
        </Card>
        <div className="form-actions">
          <button type="submit" className="btn btn-primary" disabled={busy}>{busy ? 'Creating…' : 'Create token'}</button>
          <a className="btn" href="#/tokens">Cancel</a>
        </div>
      </form>
    </div>
  );
}

function Secret({ tok }: { tok: Created }) {
  const [said, setSaid] = useState('');
  const field = useRef<HTMLInputElement>(null);
  useTitle('Token ' + tok.name);

  const copy = () => {
    const manual = () => {
      field.current?.select();
      setSaid('Press Ctrl+C to copy.');
    };
    // The browser has no clipboard on plain HTTP (no TLS proxy in front).
    if (!navigator.clipboard) manual();
    else navigator.clipboard.writeText(tok.secret).then(() => setSaid('Copied.'), manual);
  };

  return (
    <div className="r-page r-ipam-form">
      <Crumbs trail={[['Tokens', '#/tokens'], [tok.name, null]]} />
      <Head title={'Token ' + tok.name} sub="Created" />
      <Card title="Secret">
        <p>Copy it now: it is shown this once. A lost secret can&apos;t be read back, only replaced.</p>
        <div className="field">
          <label htmlFor="tk-secret">Secret</label>
          <input ref={field} id="tk-secret" className="mono" type="text" readOnly autoComplete="off" spellCheck={false} value={tok.secret}
            onFocus={(e) => e.target.select()} />
        </div>
        <div className="r-actions">
          <button type="button" className="btn btn-primary" onClick={copy}>Copy</button>
          <a className="btn" href={'#/tokens?sel=' + tok.id}>Done</a>
          <span className="muted" role="status">{said}</span>
        </div>
      </Card>
    </div>
  );
}
