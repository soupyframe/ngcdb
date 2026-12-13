// SPDX-License-Identifier: AGPL-3.0-only

// The address record form: #/ipam/addresses/new[?address=&ci=],
// #/ipam/addresses/new?prefix=<id> (allocate) and
// #/ipam/addresses/<id>/edit. What should this address record say?
// Allocating leaves the address to the server: POST
// /api/prefixes/{id}/allocate takes the prefix's first free address under
// a lock, so two people allocating at once never get the same one. The
// server's "key: message" errors show on their field. Everything is
// written as source "ui".
import { useEffect, useState, type FormEvent } from 'react';
import type { Host } from '../host';
import { Card, Crumbs, ErrorBox, Head } from '../ui/parts';
import { problemsOfError } from '../ciform/fields';
import { ADDRESS_STATUSES, UI_SOURCE, UUID_RE, hostOf, type AddressRecord, type Free } from './model';
import { CISelect } from './parts';
import { TextField, useProblems, useTitle } from './form';

const STATUS_LABEL: Record<string, string> = { dhcp: 'DHCP' };
const KEYS = new Set(['address', 'status', 'ci_id', 'dns_name', 'description']);

export function AddressFormPage({ host }: { host: Host }) {
  const id = host.id;
  const prefixID = id ? '' : host.query.get('prefix') || '';
  const [data, setData] = useState<{ rec: AddressRecord | null; free: Free | null } | null>(null);
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    if (id && !UUID_RE.test(id)) return;
    Promise.all([
      id ? host.api<AddressRecord>('/ip-addresses/' + id) : Promise.resolve(null),
      prefixID ? host.api<Free>('/prefixes/' + encodeURIComponent(prefixID) + '/free') : Promise.resolve(null),
    ]).then(([rec, free]) => setData({ rec, free }), setError);
  }, [host, id, prefixID]);

  if (id && !UUID_RE.test(id)) {
    return (
      <div className="r-page">
        <Head title="Not an address record id" />
        <p><a href="#/ipam/addresses">Back to the address records</a></p>
      </div>
    );
  }
  if (error) return <ErrorBox error={error} />;
  if (!data) return <p className="loading" role="status">Loading address record…</p>;
  return <AddressForm host={host} rec={data.rec} free={data.free} />;
}

function AddressForm({ host, rec, free }: { host: Host; rec: AddressRecord | null; free: Free | null }) {
  const q = host.query;
  const prefix = free?.prefix;
  const next = free?.addresses || [];
  const allocating = !!prefix;
  const blocked = allocating && (prefix.status !== 'active' || !next.length);
  const [address, setAddress] = useState(rec?.address ? hostOf(rec.address) : q.get('address') || '');
  const [status, setStatus] = useState(rec?.status || 'active');
  const [ciID, setCI] = useState(rec ? rec.ci_id || '' : UUID_RE.test(q.get('ci') || '') ? q.get('ci')! : '');
  const [dns, setDNS] = useState(rec?.dns_name || '');
  const [desc, setDesc] = useState(rec?.description || '');
  const [busy, setBusy] = useState(false);
  const pr = useProblems(KEYS);

  const title = rec ? 'Edit ' + hostOf(rec.address) : prefix ? 'Allocate in ' + prefix.prefix : 'New address record';
  useTitle(title);

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    pr.clear();
    const body: Record<string, unknown> = { status, ci_id: ciID, dns_name: dns.trim(), description: desc.trim(), source: UI_SOURCE };
    if (!allocating) {
      body.address = address.trim();
      if (!body.address) { pr.show('Fix these before saving:', ['address: required']); return; }
    }
    setBusy(true);
    try {
      let saved: AddressRecord;
      if (rec) saved = await host.api<AddressRecord>('/ip-addresses/' + rec.id, { method: 'PATCH', body });
      else if (allocating) saved = await host.api<AddressRecord>('/prefixes/' + prefix.id + '/allocate', { method: 'POST', body });
      else saved = await host.api<AddressRecord>('/ip-addresses', { method: 'POST', body });
      host.go('#/ipam/addresses?sel=' + saved.id, (rec ? 'Saved ' : allocating ? 'Allocated ' : 'Created a record for ') + hostOf(saved.address) + '.');
    } catch (e) {
      setBusy(false);
      pr.show(rec ? 'Not saved:' : 'Not created:', problemsOfError(e));
    }
  };

  const back = rec ? '#/ipam/addresses?sel=' + rec.id : allocating ? '#/ipam/prefixes?sel=' + prefix.id : '#/ipam/addresses';
  const label = rec ? 'Save changes' : allocating ? 'Allocate' : 'Create record';
  const err = pr.err;
  const set = (k: string, f: (v: string) => void) => (v: string) => { f(v); pr.clearKey(k); };

  return (
    <div className="r-page r-ipam-form">
      <Crumbs trail={[
        ['Address records', '#/ipam/addresses'],
        ...(rec ? [[hostOf(rec.address), back], ['Edit', null]] as [string, string | null][]
          : allocating ? [[prefix.prefix, back], ['Allocate', null]] as [string, string | null][]
          : [['New', null]] as [string, string | null][]),
      ]} />
      <Head title={title} sub="IPAM address record" />
      <form className="r-form" noValidate onSubmit={submit}>
        {pr.summaryBox}
        {allocating && prefix.status !== 'active' ? (
          <div className="error-box" role="alert">{prefix.prefix} is {prefix.status}; only active prefixes hand out addresses.</div>
        ) : allocating && !next.length ? (
          <div className="error-box" role="alert">{prefix.prefix} has no free address.</div>
        ) : allocating ? (
          <p className="r-notice">
            Saving takes the first free address of <span className="mono">{prefix.prefix}</span>, now <strong className="mono">{next[0]}</strong>.
            {' '}Addresses with a record, in a CI attribute or in a child prefix are skipped.
          </p>
        ) : null}
        <Card title="Record">
          <div className="form-grid">
            {allocating ? null : <TextField id="ip-address" label="Address" value={address} onChange={set('address', setAddress)} error={err('address')} placeholder="192.0.2.10" mono help="IPv4 or IPv6, without a prefix length." />}
            <div className="field form-field">
              <label htmlFor="ip-status">Status</label>
              <select id="ip-status" value={status} aria-invalid={err('status') ? true : undefined} onChange={(e) => set('status', setStatus)(e.target.value)}>
                {ADDRESS_STATUSES.map((s) => <option key={s} value={s}>{STATUS_LABEL[s] || s}</option>)}
              </select>
              <div className="help">Reserved: kept free. DHCP: handed out by a DHCP server. Deprecated: on its way out.</div>
              {err('status') ? <div className="field-error">{err('status')}</div> : null}
            </div>
            <TextField id="ip-dns" label="DNS name" value={dns} onChange={set('dns_name', setDNS)} error={err('dns_name')} placeholder="app01.example.local" mono />
            <TextField id="ip-desc" label="Description" value={desc} onChange={set('description', setDesc)} error={err('description')} />
            <CISelect host={host} id="ip-ci" value={ciID} onChange={set('ci_id', setCI)} error={err('ci_id')} />
          </div>
        </Card>
        <div className="form-actions">
          <button type="submit" className="btn btn-primary" disabled={busy || blocked}>{busy ? 'Saving…' : label}</button>
          <a className="btn" href={back}>Cancel</a>
        </div>
      </form>
    </div>
  );
}
