// SPDX-License-Identifier: AGPL-3.0-only

// Unseen records (#/ipam/unseen[?view=kept]&sel=): which reservations has
// nothing answered from for 30 days? Active and reserved address records
// in prefixes the sweep has looked at for that long. Delete the record
// (logged; the address is free again), edit it, or keep it (a dismissal in
// queue "unseen": a device that is off, or that the scanner can't reach).
import { useEffect, useMemo, useState } from 'react';
import { Explorer, type Column } from '../Explorer';
import { Time } from '../format';
import type { Host } from '../host';
import { ErrorBox, Head, StatusBadge } from '../ui/parts';
import type { CI } from '../ci/model';
import { hostOf, resolveHref, UI_SOURCE, type UnseenRecord } from './model';
import { CIName, FilterBar, countText, useFilter, useNames } from './parts';

export const UNSEEN_DAYS = 30;

export function Unseen({ host }: { host: Host }) {
  const kept = host.query.get('view') === 'kept';
  const [rows, setRows] = useState<UnseenRecord[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const names = useNames(host);

  useEffect(() => {
    document.title = (kept ? 'Kept records' : 'Unseen records') + ' · ngcdb';
    setRows(null);
    host.api<UnseenRecord[]>('/unseen-records' + (kept ? '?kept=true' : '')).then((r) => setRows(r || []), setError);
  }, [host, kept]);
  useEffect(() => {
    if (rows) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
  }, [rows !== null]); // eslint-disable-line react-hooks/exhaustive-deps

  const text = useMemo(() => (u: UnseenRecord) =>
    [u.record.address, u.record.status, u.record.dns_name, u.record.description, u.prefix.prefix].join('\n'), []);
  const f = useFilter(host, rows || [], text);

  if (error) return <ErrorBox error={error} />;
  if (!rows) return <p className="loading" role="status">Loading records…</p>;

  const columns: Column<UnseenRecord>[] = [
    { label: 'Address', cell: (u) => <span className="mono">{hostOf(u.record.address)}</span> },
    { label: 'Status', className: 'r-col-status', cell: (u) => <StatusBadge status={u.record.status} /> },
    {
      label: 'Record',
      cell: (u) => [u.record.dns_name, u.record.description].filter(Boolean).join(' · ') || (u.record.ci_id ? <CIName id={u.record.ci_id} names={names} /> : null),
    },
    { label: 'Last seen', cell: (u) => (u.last_seen ? <Time iso={u.last_seen} rel /> : 'never') },
    { label: 'Prefix', cell: (u) => <span className="mono">{u.prefix.prefix}</span> },
  ];
  const drop = (u: UnseenRecord) => setRows((rs) => (rs || []).filter((r) => r.record.id !== u.record.id));
  const other = kept
    ? <a href="#/ipam/unseen">Back to the unseen records</a>
    : <a href="#/ipam/unseen?view=kept">Kept records</a>;

  return (
    <div className="r-page r-ipam">
      <Head
        title={kept ? 'Kept records' : 'Unseen records'}
        sub={kept
          ? <>Records you kept although nothing answers from them. Review one again to put it back on the list. {other}</>
          : <>Active and reserved address records that nothing has answered from for {UNSEEN_DAYS} days, in prefixes the network sweep has looked at for that long. Likely stale. {other}</>}
      />
      {rows.length === 0 ? (
        <p className="r-empty">
          {kept
            ? 'No kept records.'
            : <>No unseen records. A record shows here once the sweep has looked at its prefix for {UNSEEN_DAYS} days without an answer from it.</>}
        </p>
      ) : (
        <>
          <FilterBar value={f.value} onChange={f.setValue} label="records" count={countText(f.shown.length, rows.length, 'record', 'records', f.filtering)} />
          <Explorer
            host={host}
            caption={kept ? 'Kept records' : 'Unseen records'}
            rows={f.shown}
            columns={columns}
            rowKey={(u) => u.record.id}
            preview={(u) => <UnseenPreview key={u.record.id} host={host} u={u} names={names} onDone={drop} />}
            selected={host.query.get('sel') || ''}
          />
        </>
      )}
    </div>
  );
}

function UnseenPreview({ host, u, names, onDone }: {
  host: Host;
  u: UnseenRecord;
  names: Map<string, CI> | null;
  onDone(u: UnseenRecord): void;
}) {
  const r = u.record;
  const addr = hostOf(r.address);
  const act = async (call: () => Promise<unknown>, what: string) => {
    try {
      await call();
    } catch (e) {
      await host.ask({ title: 'Could not ' + what, body: (e as Error).message, confirmLabel: '' });
      return;
    }
    onDone(u);
  };
  const del = async () => {
    const ok = await host.ask({
      title: 'Delete the address record for ' + addr + '?',
      body: "The address becomes free unless a CI still reports it. The change log keeps the record's last state.",
      confirmLabel: 'Delete record',
      danger: true,
    });
    if (ok) await act(() => host.api('/ip-addresses/' + r.id + '?source=' + UI_SOURCE, { method: 'DELETE' }), 'delete the record');
  };
  const keep = () => act(() => host.api('/dismissals', {
    method: 'POST',
    body: { queue: 'unseen', key: r.id, note: addr, ...(r.ci_id ? { ci_id: r.ci_id } : {}), source: UI_SOURCE },
  }), 'keep the record');
  const review = () => act(() => host.api('/dismissals/' + u.kept + '?source=' + UI_SOURCE, { method: 'DELETE' }), 'put the record back');

  return (
    <div className="r-pv">
      <h2 className="r-pv-name mono">{addr}</h2>
      <div className="r-pv-sub"><StatusBadge status={r.status} /></div>
      <div className="r-pv-actions">
        {u.kept ? (
          <button type="button" className="btn btn-primary btn-small" onClick={review}>Review again</button>
        ) : (
          <>
            <button type="button" className="btn btn-small btn-danger" onClick={del}>Delete record</button>
            <button type="button" className="btn btn-small" onClick={keep}>Keep</button>
          </>
        )}
        <a className="btn btn-small" href={'#/ipam/addresses/' + r.id + '/edit'}>Edit</a>
      </div>
      <dl className="kv">
        {r.dns_name ? <><dt>DNS name</dt><dd className="mono">{r.dns_name}</dd></> : null}
        {r.description ? <><dt>Description</dt><dd>{r.description}</dd></> : null}
        {r.ci_id ? <><dt>CI</dt><dd><CIName id={r.ci_id} names={names} /></dd></> : null}
        <dt>Last seen</dt>
        <dd>{u.last_seen ? <Time iso={u.last_seen} rel /> : 'never'}</dd>
        <dt>Prefix</dt>
        <dd><a className="mono" href={'#/ipam/prefixes?sel=' + u.prefix.id}>{u.prefix.prefix}</a>, swept since <Time iso={u.swept_since} rel /></dd>
        <dt>Updated</dt>
        <dd><Time iso={r.updated_at} rel /></dd>
      </dl>
      <p className="muted">
        <strong>Keep</strong> it if the device is off or the scanner can&apos;t reach it: it leaves this list until you review it again.
        {' '}<a href={resolveHref(r.address)}>Resolve it</a> for the details.
      </p>
    </div>
  );
}
