// SPDX-License-Identifier: AGPL-3.0-only

// The range form: #/ipam/ranges/new[?start=&end=&prefix=<id>] and
// #/ipam/ranges/<id>/edit. Which block of addresses is set aside, and why:
// a DHCP pool or a reserved block. Ranges never overlap, and their
// addresses are never handed out. The server's "key: message" problems
// show on their field. Written as source "ui".
import { useEffect, useState, type FormEvent } from 'react';
import type { Host } from '../host';
import { Card, Crumbs, ErrorBox, Head } from '../ui/parts';
import { problemsOfError } from '../ciform/fields';
import { RANGE_STATUSES, UI_SOURCE, UUID_RE, rangeText, type IPRange } from './model';
import { TextField, useProblems, useTitle } from './form';

const KEYS = new Set(['start_address', 'end_address', 'status', 'name', 'description']);

const STATUS_HELP: Record<string, string> = {
  dhcp: 'A DHCP pool: leased to whatever asks, so the sweep seeing its addresses is no unknown machine.',
  reserved: 'Set aside: for printers, a future cluster or anything kept out of allocation.',
};

export function RangeFormPage({ host }: { host: Host }) {
  const id = host.id;
  const [r, setR] = useState<IPRange | null | undefined>(id ? undefined : null);
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    if (!id || !UUID_RE.test(id)) return;
    host.api<IPRange>('/ip-ranges/' + id).then(setR, setError);
  }, [host, id]);

  if (id && !UUID_RE.test(id)) {
    return (
      <div className="r-page">
        <Head title="Not a range id" />
        <p><a href="#/ipam/ranges">Back to the ranges</a></p>
      </div>
    );
  }
  if (error) return <ErrorBox error={error} />;
  if (r === undefined) return <p className="loading" role="status">Loading range…</p>;
  return <RangeForm host={host} r={r} />;
}

function RangeForm({ host, r }: { host: Host; r: IPRange | null }) {
  const q = host.query;
  const [start, setStart] = useState(r ? r.start_address : q.get('start') || '');
  const [end, setEnd] = useState(r ? r.end_address : q.get('end') || '');
  const [status, setStatus] = useState(r?.status || 'reserved');
  const [name, setName] = useState(r?.name || '');
  const [desc, setDesc] = useState(r?.description || '');
  const [busy, setBusy] = useState(false);
  const pr = useProblems(KEYS);
  const set = (k: string, f: (v: string) => void) => (v: string) => { f(v); pr.clearKey(k); };

  const title = r ? 'Edit range ' + rangeText(r) : 'New range';
  useTitle(title);

  // Back to the prefix it was started from, else the ranges.
  const fromPrefix = q.get('prefix') || '';
  const back = r ? '#/ipam/ranges?sel=' + r.id : UUID_RE.test(fromPrefix) ? '#/ipam/prefixes?sel=' + fromPrefix : '#/ipam/ranges';

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    pr.clear();
    const body = { start_address: start.trim(), end_address: end.trim(), status, name: name.trim(), description: desc.trim(), source: UI_SOURCE };
    const missing = [!body.start_address && 'start_address: required', !body.end_address && 'end_address: required'].filter(Boolean) as string[];
    if (missing.length) { pr.show('Fix these before saving:', missing); return; }
    setBusy(true);
    try {
      const saved = r
        ? await host.api<IPRange>('/ip-ranges/' + r.id, { method: 'PATCH', body })
        : await host.api<IPRange>('/ip-ranges', { method: 'POST', body });
      host.go('#/ipam/ranges?sel=' + saved.id, (r ? 'Saved' : 'Created') + ' the range ' + rangeText(saved) + '.');
    } catch (e) {
      setBusy(false);
      pr.show(r ? 'Not saved:' : 'Not created:', problemsOfError(e).map((x) =>
        /^already exists/.test(x) ? 'start_address: this range already exists' : x));
    }
  };

  return (
    <div className="r-page r-ipam-form">
      <Crumbs trail={[
        ['Ranges', '#/ipam/ranges'],
        ...(r ? [[rangeText(r), back], ['Edit', null]] as [string, string | null][] : [['New', null]] as [string, string | null][]),
      ]} />
      <Head title={title} sub="IPAM range" />
      <form className="r-form" noValidate onSubmit={submit}>
        {pr.summaryBox}
        <Card title="Range">
          <div className="form-grid">
            <TextField id="rg-start" label="First address" value={start} onChange={set('start_address', setStart)} error={pr.err('start_address')}
              placeholder="192.0.2.100" mono />
            <TextField id="rg-end" label="Last address" value={end} onChange={set('end_address', setEnd)} error={pr.err('end_address')}
              placeholder="192.0.2.199" mono help="Both included. A range may not overlap another." />
            <div className="field form-field">
              <label htmlFor="rg-status">Status</label>
              <select id="rg-status" value={status} aria-invalid={pr.err('status') ? true : undefined}
                aria-describedby="rg-status-help" onChange={(e) => set('status', setStatus)(e.target.value)}>
                {RANGE_STATUSES.map((s) => <option key={s} value={s}>{s === 'dhcp' ? 'DHCP pool' : s}</option>)}
              </select>
              <div id="rg-status-help" className="help">{STATUS_HELP[status]} Never handed out.</div>
              {pr.err('status') ? <div className="field-error">{pr.err('status')}</div> : null}
            </div>
            <TextField id="rg-name" label="Name" value={name} onChange={set('name', setName)} error={pr.err('name')} placeholder="office pool" />
            <TextField id="rg-desc" label="Description" value={desc} onChange={set('description', setDesc)} error={pr.err('description')} />
          </div>
        </Card>
        <div className="form-actions">
          <button type="submit" className="btn btn-primary" disabled={busy}>{busy ? 'Saving…' : r ? 'Save changes' : 'Create range'}</button>
          <a className="btn" href={back}>Cancel</a>
        </div>
      </form>
    </div>
  );
}
