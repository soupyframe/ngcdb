// SPDX-License-Identifier: AGPL-3.0-only

// The prefix form: #/ipam/prefixes/new[?cidr=&vlan=<id>&site=&owner=] and
// #/ipam/prefixes/<id>/edit. What is this prefix, where is it and which
// VLAN carries it? ngcdb is the source of truth for prefixes:
// they are made here, and `ngcdbctl ipam export` backs them
// up. The server's "key: message" problems show on their field. Written as
// source "ui".
import { useEffect, useMemo, useState, type FormEvent } from 'react';
import type { Host } from '../host';
import { Card, Crumbs, ErrorBox, Head } from '../ui/parts';
import { problemsOfError } from '../ciform/fields';
import { PREFIX_STATUSES, UI_SOURCE, UUID_RE, vlanText, type Prefix, type VLAN } from './model';
import { TextField, useProblems, useTitle } from './form';
import type { CI } from '../ci/model';
import { schemaOf, type CIType } from '../schema';

const KEYS = new Set(['prefix', 'status', 'vlan_id', 'site', 'description', 'name', 'owner', 'gateway', 'scan', 'scanner_ci']);

// AGENT_HOSTS are the CIs the agent reported in the last day. Of those,
// the hosts (types with x-ngcdb-inventory) can scan a prefix; the agent
// also reports a host's endpoints and containers, which can't. An agent
// reports every 10 minutes, so one quiet for a day has stopped.
const AGENT_HOSTS = '/cis?' + new URLSearchParams({ filter: 'seen.agent:ge:now-24h' });

export function hostsOnly(cis: CI[], types: CIType[]): CI[] {
  const hostTypes = new Set(types.filter((t) => schemaOf(t)['x-ngcdb-inventory'] === true).map((t) => t.name));
  return cis.filter((c) => hostTypes.has(c.type));
}

export function PrefixFormPage({ host }: { host: Host }) {
  const id = host.id;
  const [data, setData] = useState<{ p: Prefix | null; vlans: VLAN[]; scanners: CI[] } | null>(null);
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    if (id && !UUID_RE.test(id)) return;
    Promise.all([
      id ? host.api<Prefix>('/prefixes/' + id) : Promise.resolve(null),
      host.api<VLAN[]>('/vlans'),
      host.api<CI[]>(AGENT_HOSTS).catch(() => [] as CI[]),
      host.api<CIType[]>('/types').catch(() => [] as CIType[]),
    ]).then(async ([p, vlans, scanners, types]) => {
      const list = hostsOnly(scanners || [], types || []);
      // The current scanner stays offered even if its agent went quiet.
      if (p?.scanner_ci && !list.some((c) => c.id === p.scanner_ci)) {
        const cur = await host.api<CI>('/cis/' + p.scanner_ci).catch(() => null);
        if (cur) list.push(cur);
      }
      list.sort((a, b) => a.name.localeCompare(b.name));
      setData({ p, vlans: vlans || [], scanners: list });
    }, setError);
  }, [host, id]);

  if (id && !UUID_RE.test(id)) {
    return (
      <div className="r-page">
        <Head title="Not a prefix id" />
        <p><a href="#/ipam/prefixes">Back to the prefixes</a></p>
      </div>
    );
  }
  if (error) return <ErrorBox error={error} />;
  if (!data) return <p className="loading" role="status">Loading prefix…</p>;
  return <PrefixForm host={host} p={data.p} vlans={data.vlans} scanners={data.scanners} />;
}

function PrefixForm({ host, p, vlans, scanners }: { host: Host; p: Prefix | null; vlans: VLAN[]; scanners: CI[] }) {
  const q = host.query;
  const [prefix, setPrefix] = useState(p?.prefix || q.get('cidr') || '');
  const [name, setName] = useState(p?.name || '');
  const [owner, setOwner] = useState(p ? p.owner || '' : q.get('owner') || '');
  const [gateway, setGateway] = useState(p?.gateway || '');
  const [status, setStatus] = useState(p?.status || 'active');
  const [vlanID, setVLAN] = useState(p ? p.vlan_id || '' : vlans.some((v) => v.id === q.get('vlan')) ? q.get('vlan')! : '');
  const [site, setSite] = useState(p ? p.site : q.get('site') || '');
  const [desc, setDesc] = useState(p?.description || '');
  const [scan, setScan] = useState(!!p?.scan);
  const [scanner, setScanner] = useState(p?.scanner_ci || '');
  const [busy, setBusy] = useState(false);
  const pr = useProblems(KEYS);
  const set = (k: string, f: (v: string) => void) => (v: string) => { f(v); pr.clearKey(k); };

  const title = p ? 'Edit ' + p.prefix : 'New prefix';
  useTitle(title);

  // VLANs by site, then VLAN ID; the prefix's own site first.
  const sorted = useMemo(() => [...vlans].sort((a, b) =>
    Number(b.site === site) - Number(a.site === site) || a.site.localeCompare(b.site) || a.vid - b.vid), [vlans, site]);
  const vlan = vlans.find((v) => v.id === vlanID);

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    pr.clear();
    const body = {
      prefix: prefix.trim(), status, vlan_id: vlanID, site: site.trim(), description: desc.trim(),
      name: name.trim(), owner: owner.trim(), gateway: gateway.trim(), scan, scanner_ci: scan ? scanner : '', source: UI_SOURCE,
    };
    if (!body.prefix) { pr.show('Fix these before saving:', ['prefix: required']); return; }
    setBusy(true);
    try {
      const saved = p
        ? await host.api<Prefix>('/prefixes/' + p.id, { method: 'PATCH', body })
        : await host.api<Prefix>('/prefixes', { method: 'POST', body });
      host.go('#/ipam/prefixes?sel=' + saved.id, (p ? 'Saved ' : 'Created ') + saved.prefix + '.');
    } catch (e) {
      setBusy(false);
      pr.show(p ? 'Not saved:' : 'Not created:', problemsOfError(e).map((x) =>
        /^already exists/.test(x) ? 'prefix: ' + body.prefix + ' already exists' : x));
    }
  };

  const back = p ? '#/ipam/prefixes?sel=' + p.id : '#/ipam/prefixes';
  return (
    <div className="r-page r-ipam-form">
      <Crumbs trail={[
        ['Prefixes', '#/ipam/prefixes'],
        ...(p ? [[p.prefix, back], ['Edit', null]] as [string, string | null][] : [['New', null]] as [string, string | null][]),
      ]} />
      <Head title={title} sub="IPAM prefix" />
      <form className="r-form" noValidate onSubmit={submit}>
        {pr.summaryBox}
        <Card title="Prefix">
          <div className="form-grid">
            <TextField id="pf-prefix" label="Prefix" value={prefix} onChange={set('prefix', setPrefix)} error={pr.err('prefix')}
              placeholder="192.0.2.0/24" mono help="Network address and length, IPv4 or IPv6; host bits must be zero. A prefix inside another is its child." />
            <div className="field form-field">
              <label htmlFor="pf-status">Status</label>
              <select id="pf-status" value={status} aria-invalid={pr.err('status') ? true : undefined}
                aria-describedby="pf-status-help" onChange={(e) => set('status', setStatus)(e.target.value)}>
                {PREFIX_STATUSES.map((s) => <option key={s} value={s}>{s}</option>)}
              </select>
              <div id="pf-status-help" className="help">Only active prefixes hand out addresses. Reserved: set aside. Deprecated: on its way out.</div>
              {pr.err('status') ? <div className="field-error">{pr.err('status')}</div> : null}
            </div>
            <TextField id="pf-name" label="Name" value={name} onChange={set('name', setName)} error={pr.err('name')} placeholder="app servers" />
            <TextField id="pf-gateway" label="Gateway" value={gateway} onChange={set('gateway', setGateway)} error={pr.err('gateway')}
              placeholder="192.0.2.1" mono help="An address of the prefix; never handed out." />
            <TextField id="pf-site" label="Site" value={site} onChange={set('site', setSite)} error={pr.err('site')} placeholder="dc1"
              help="Where the prefix is: its location." />
            <TextField id="pf-owner" label="Owner" value={owner} onChange={set('owner', setOwner)} error={pr.err('owner')} placeholder="team-network" />
            <div className="field form-field">
              <label htmlFor="pf-vlan">VLAN</label>
              <select id="pf-vlan" value={vlanID} aria-invalid={pr.err('vlan_id') ? true : undefined}
                aria-describedby="pf-vlan-help" onChange={(e) => set('vlan_id', setVLAN)(e.target.value)}>
                <option value="">(no VLAN)</option>
                {sorted.map((v) => <option key={v.id} value={v.id}>{vlanText(v)}</option>)}
              </select>
              <div id="pf-vlan-help" className="help">
                {vlan && site.trim() && vlan.site && vlan.site !== site.trim()
                  ? 'This VLAN is at ' + vlan.site + ', not ' + site.trim() + '.'
                  : vlans.length ? 'VLANs at this prefix\'s site are listed first.' : <>No VLANs yet: <a href="#/ipam/vlans/new">create one</a>.</>}
              </div>
              {pr.err('vlan_id') ? <div className="field-error">{pr.err('vlan_id')}</div> : null}
            </div>
            <TextField id="pf-desc" label="Description" value={desc} onChange={set('description', setDesc)} error={pr.err('description')} />
            <div className="field form-field">
              <label>
                <input type="checkbox" id="pf-scan" checked={scan} aria-describedby="pf-scan-help"
                  onChange={(e) => { setScan(e.target.checked); pr.clearKey('scan'); }} />{' '}Scan for responding addresses
              </label>
              <div id="pf-scan-help" className="help">
                Pings the prefix (IPv4, up to a /16) about hourly and reads the scanner&apos;s ARP table. An address seen responding is never handed out.
              </div>
            </div>
            {scan ? (
              <div className="field form-field">
                <label htmlFor="pf-scanner">Scanned by</label>
                <select id="pf-scanner" value={scanner} aria-invalid={pr.err('scanner_ci') ? true : undefined}
                  aria-describedby={pr.err('scanner_ci') ? 'pf-scanner-err' : 'pf-scanner-help'}
                  onChange={(e) => { setScanner(e.target.value); pr.clearKey('scanner_ci'); }}>
                  <option value="">(a scan token, not an agent)</option>
                  {scanners.map((c) => <option key={c.id} value={c.id}>{c.name} ({c.type})</option>)}
                </select>
                <div id="pf-scanner-help" className="help">
                  {scanners.length
                    ? 'A host whose ngcdb-agent reported in the last day. Its agent sweeps the prefix; pick one that can reach it.'
                    : 'No host has reported through ngcdb-agent in the last day.'}
                </div>
                {pr.err('scanner_ci') ? <div id="pf-scanner-err" className="field-error">{pr.err('scanner_ci')}</div> : null}
              </div>
            ) : null}
          </div>
        </Card>
        <div className="form-actions">
          <button type="submit" className="btn btn-primary" disabled={busy}>{busy ? 'Saving…' : p ? 'Save changes' : 'Create prefix'}</button>
          <a className="btn" href={back}>Cancel</a>
        </div>
      </form>
    </div>
  );
}
