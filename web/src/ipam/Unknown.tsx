// SPDX-License-Identifier: AGPL-3.0-only

// Unknown addresses (#/ipam/unknown?q=&sel=): what did the network sweep
// find that ngcdb can't account for? Every address seen responding with no
// address record and no CI, in one list, so they can be worked down to
// none: record one (a reservation, a device that isn't a CI, or a CI's
// address), add the host it is, or forget it (the sweep adds it back if it
// answers again). Until then it is never handed out.
import { useEffect, useMemo, useState } from 'react';
import { Explorer, type Column } from '../Explorer';
import { Time } from '../format';
import type { Host } from '../host';
import { ErrorBox, Head } from '../ui/parts';
import { methodsText, resolveHref, UI_SOURCE, type UnknownAddress } from './model';
import { FilterBar, countText, useFilter } from './parts';

export function Unknown({ host }: { host: Host }) {
  const [rows, setRows] = useState<UnknownAddress[] | null>(null);
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    document.title = 'Unknown addresses · ngcdb';
    host.api<UnknownAddress[]>('/unknown-addresses').then((r) => setRows(r || []), setError);
  }, [host]);
  useEffect(() => {
    if (rows) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
  }, [rows !== null]); // eslint-disable-line react-hooks/exhaustive-deps

  const text = useMemo(() => (u: UnknownAddress) => [u.address, u.prefix?.prefix || '', u.methods.join(' ')].join('\n'), []);
  const f = useFilter(host, rows || [], text);

  if (error) return <ErrorBox error={error} />;
  if (!rows) return <p className="loading" role="status">Loading unknown addresses…</p>;

  const columns: Column<UnknownAddress>[] = [
    { label: 'Address', cell: (u) => <span className="mono">{u.address}</span> },
    { label: 'Prefix', cell: (u) => (u.prefix ? <span className="mono">{u.prefix.prefix}</span> : null) },
    { label: 'Seen by', cell: (u) => methodsText(u.sightings) },
    { label: 'Last seen', cell: (u) => <Time iso={u.last_seen} rel /> },
  ];
  const forgotten = (u: UnknownAddress) => setRows((rs) => (rs || []).filter((r) => r.address !== u.address));

  return (
    <div className="r-page r-ipam">
      <Head title="Unknown addresses"
        sub="Seen responding by the network sweep, with no address record and no CI. They are never handed out until you record or forget them." />
      {rows.length === 0 ? (
        <p className="r-empty">
          No unknown addresses. Every address the sweep saw has a record or a CI. Prefixes are swept when <em>Scan for responding addresses</em> is ticked on them.
        </p>
      ) : (
        <>
          <FilterBar value={f.value} onChange={f.setValue} label="unknown addresses" count={countText(f.shown.length, rows.length, 'address', 'addresses', f.filtering)} />
          <Explorer
            host={host}
            caption="Unknown addresses"
            rows={f.shown}
            columns={columns}
            rowKey={(u) => u.address}
            preview={(u) => <UnknownPreview key={u.address} host={host} u={u} onForgotten={forgotten} />}
            selected={host.query.get('sel') || ''}
          />
        </>
      )}
    </div>
  );
}

function UnknownPreview({ host, u, onForgotten }: { host: Host; u: UnknownAddress; onForgotten(u: UnknownAddress): void }) {
  const forget = async () => {
    const ok = await host.ask({
      title: 'Forget ' + u.address + '?',
      body: 'Its sightings are deleted, so it can be handed out again. If it still answers, the next sweep finds it again. The change log keeps what was deleted.',
      confirmLabel: 'Forget it',
      danger: true,
    });
    if (!ok) return;
    try {
      for (const s of u.sightings) {
        await host.api('/seen-addresses/' + s.id + '?source=' + UI_SOURCE, { method: 'DELETE' });
      }
    } catch (e) {
      await host.ask({ title: 'Could not forget the address', body: (e as Error).message, confirmLabel: '' });
      return;
    }
    onForgotten(u);
  };
  const recordHref = '#/ipam/addresses/new?' + new URLSearchParams({ address: u.address });
  return (
    <div className="r-pv">
      <h2 className="r-pv-name mono">{u.address}</h2>
      <div className="r-pv-sub">no address record, no CI</div>
      <div className="r-pv-actions">
        <a className="btn btn-primary btn-small" href={recordHref}>Record it</a>
        <a className="btn btn-small" href="#/hosts/new">Add a host</a>
        <span className="r-spacer" />
        <button type="button" className="btn btn-small" onClick={forget}>Forget</button>
      </div>
      <dl className="kv">
        <dt>Prefix</dt>
        <dd>{u.prefix ? <a className="mono" href={'#/ipam/prefixes?sel=' + u.prefix.id}>{u.prefix.prefix}</a> : 'none'}</dd>
        <dt>Seen by</dt>
        <dd>{methodsText(u.sightings)}</dd>
        <dt>First seen</dt>
        <dd><Time iso={u.first_seen} rel /></dd>
        <dt>Last seen</dt>
        <dd><Time iso={u.last_seen} rel /></dd>
        <dt>Sources</dt>
        <dd>{u.sightings.map((s) => s.source).join(', ')}</dd>
      </dl>
      <p className="muted">
        <strong>Record it</strong> for a reservation, a device that isn&apos;t a CI, or a CI&apos;s address (pick the CI on the form).
        If it is a server or VM, <strong>Add a host</strong> installs ngcdb-agent on it. <a href={resolveHref(u.address)}>Resolve it</a> for the details.
      </p>
    </div>
  );
}
