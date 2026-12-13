// SPDX-License-Identifier: AGPL-3.0-only

// The VLAN form: #/ipam/vlans/new[?site=] and #/ipam/vlans/<id>/edit.
// Which VLAN ID, what is it called and where? A VLAN ID is unique per
// site. ngcdb is the source of truth for VLANs. The
// server's "key: message" problems show on their field. Written as source
// "ui".
import { useEffect, useState, type FormEvent } from 'react';
import type { Host } from '../host';
import { Card, Crumbs, ErrorBox, Head } from '../ui/parts';
import { problemsOfError } from '../ciform/fields';
import { UI_SOURCE, UUID_RE, type VLAN } from './model';
import { TextField, useProblems, useTitle } from './form';

const KEYS = new Set(['vid', 'name', 'site', 'description']);

export function VLANFormPage({ host }: { host: Host }) {
  const id = host.id;
  const [v, setV] = useState<VLAN | null | undefined>(id ? undefined : null);
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    if (!id || !UUID_RE.test(id)) return;
    host.api<VLAN>('/vlans/' + id).then(setV, setError);
  }, [host, id]);

  if (id && !UUID_RE.test(id)) {
    return (
      <div className="r-page">
        <Head title="Not a VLAN id" />
        <p><a href="#/ipam/vlans">Back to the VLANs</a></p>
      </div>
    );
  }
  if (error) return <ErrorBox error={error} />;
  if (v === undefined) return <p className="loading" role="status">Loading VLAN…</p>;
  return <VLANForm host={host} v={v} />;
}

function VLANForm({ host, v }: { host: Host; v: VLAN | null }) {
  const [vid, setVID] = useState(v ? String(v.vid) : '');
  const [name, setName] = useState(v?.name || '');
  const [site, setSite] = useState(v ? v.site : host.query.get('site') || '');
  const [desc, setDesc] = useState(v?.description || '');
  const [busy, setBusy] = useState(false);
  const pr = useProblems(KEYS);
  const set = (k: string, f: (x: string) => void) => (x: string) => { f(x); pr.clearKey(k); };

  const title = v ? 'Edit VLAN ' + v.vid + ' ' + v.name : 'New VLAN';
  useTitle(title);

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    pr.clear();
    const n = Number(vid.trim());
    if (!/^\d+$/.test(vid.trim()) || n < 1 || n > 4094) {
      pr.show('Fix these before saving:', ['vid: a whole number from 1 to 4094']);
      return;
    }
    const body = { vid: n, name: name.trim(), site: site.trim(), description: desc.trim(), source: UI_SOURCE };
    setBusy(true);
    try {
      const saved = v
        ? await host.api<VLAN>('/vlans/' + v.id, { method: 'PATCH', body })
        : await host.api<VLAN>('/vlans', { method: 'POST', body });
      host.go('#/ipam/vlans?sel=' + saved.id, (v ? 'Saved' : 'Created') + ' VLAN ' + saved.vid + '.');
    } catch (e) {
      setBusy(false);
      pr.show(v ? 'Not saved:' : 'Not created:', problemsOfError(e).map((x) =>
        /^already exists/.test(x) ? 'vid: VLAN ' + n + ' already exists' + (body.site ? ' at ' + body.site : ' with no site') : x));
    }
  };

  const back = v ? '#/ipam/vlans?sel=' + v.id : '#/ipam/vlans';
  return (
    <div className="r-page r-ipam-form">
      <Crumbs trail={[
        ['VLANs', '#/ipam/vlans'],
        ...(v ? [['VLAN ' + v.vid, back], ['Edit', null]] as [string, string | null][] : [['New', null]] as [string, string | null][]),
      ]} />
      <Head title={title} sub="IPAM VLAN" />
      <form className="r-form" noValidate onSubmit={submit}>
        {pr.summaryBox}
        <Card title="VLAN">
          <div className="form-grid">
            <TextField id="vl-vid" label="VLAN ID" value={vid} onChange={set('vid', setVID)} error={pr.err('vid')}
              placeholder="100" inputMode="numeric" mono help="1 to 4094, unique per site." />
            <TextField id="vl-name" label="Name" value={name} onChange={set('name', setName)} error={pr.err('name')} placeholder="servers" />
            <TextField id="vl-site" label="Site" value={site} onChange={set('site', setSite)} error={pr.err('site')} placeholder="dc1" />
            <TextField id="vl-desc" label="Description" value={desc} onChange={set('description', setDesc)} error={pr.err('description')} />
          </div>
        </Card>
        <div className="form-actions">
          <button type="submit" className="btn btn-primary" disabled={busy}>{busy ? 'Saving…' : v ? 'Save changes' : 'Create VLAN'}</button>
          <a className="btn" href={back}>Cancel</a>
        </div>
      </form>
    </div>
  );
}
