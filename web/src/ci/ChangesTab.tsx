// SPDX-License-Identifier: AGPL-3.0-only

// The CI page's Changes tab: the CI's own history (GET /api/cis/{id}/history)
// or the changes around it (GET /api/cis/{id}/changes), picked by a "This
// CI / Nearby" filter. Nearby lists changes to what could affect the CI
// (upstream by the impact rules) and to its direct neighbours, in a time
// window; a change touching only this CI stays in its own history. Both
// are one collapsed row per change that opens to who made it and the diff.
// An alert's link (?at=changes&until=…[&since=…]) opens Nearby on that
// window.
import { useMemo, useState, type ReactNode } from 'react';
import type { Host } from '../host';
import { replaceParams } from '../host';
import { Segmented, Time, actorText, plural, scalarText } from '../format';
import { Card, ErrorBox } from '../ui/parts';
import { keyLabel } from '../schema';
import type { Loaded } from './CIPage';
import { useLoad } from './OtherTabs';
import { nearbyOnly, reachedText, words, type Change, type ChangesAround, type NearbyCI } from './model';

type Show = 'ci' | 'nearby';
type Around = 'causes' | 'all';

// fieldLabel reads a change_log field: "attributes.memory_mb" → "memory MB".
const fieldLabel = (f: string) => keyLabel(f.replace(/^attributes\./, ''));

const OP = { create: 'Created', update: 'Changed', delete: 'Removed' } as Record<string, string>;
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
// hashQuery is the query as it is now: the tab and its filters change it
// without the shell mounting the page again, so host.query may be older.
const hashQuery = () => new URLSearchParams(location.hash.split('?')[1] || '');

const WINDOWS: [string, string][] = [['1h', 'hour'], ['24h', 'day'], ['7d', 'week'], ['30d', '30 days']];

// fieldsText names the fields a change touched, four at most.
function fieldsText(c: Change): string {
  const fields = [...new Set(c.diff.map((d) => fieldLabel(d.field)))];
  return fields.length ? fields.slice(0, 4).join(', ') + (fields.length > 4 ? ' and ' + (fields.length - 4) + ' more' : '') : words(c.entity);
}

const relEnd = (c: Change, f: string) => {
  const d = c.diff.find((x) => x.field === f);
  return d ? d.new ?? d.old : undefined;
};

export function ChangesTab({ host, data }: { host: Host; data: Loaded }) {
  const q = hashQuery();
  const [show, setShow] = useState<Show>(q.get('show') === 'nearby' || q.get('until') || q.get('since') ? 'nearby' : 'ci');
  const choose = (s: Show) => {
    setShow(s);
    replaceParams({ show: s === 'nearby' ? 'nearby' : '' });
  };
  const filter = (
    <Segmented<Show> legend="Show" name="chg-show" value={show} onChange={choose}
      options={[['ci', 'This CI'], ['nearby', 'Nearby']]} />
  );
  return show === 'ci'
    ? <OwnChanges host={host} data={data} filter={filter} />
    : <NearbyChanges host={host} data={data} filter={filter} />;
}

// useShow renders a diff value; UUIDs (a relationship's ends) read as CI names.
function useShow(names: Map<string, { name: string }>) {
  return useMemo(() => (v: unknown): string => {
    if (typeof v === 'string' && UUID.test(v)) return names.get(v)?.name || 'a CI';
    return scalarText(v);
  }, [names]);
}

function useOpen() {
  const [open, setOpen] = useState<Set<number>>(new Set());
  const toggle = (id: number) => {
    const n = new Set(open);
    if (n.has(id)) n.delete(id); else n.add(id);
    setOpen(n);
  };
  return { open, toggle };
}

// Row is one change: a button with the collapsed line, then (open) who made
// it, anything extra, and the diff.
function Row({ c, open, toggle, op, what, show, extra }: {
  c: Change;
  open: boolean;
  toggle(id: number): void;
  op: string;
  what: ReactNode;
  show(v: unknown): string;
  extra?: ReactNode;
}) {
  return (
    <li>
      <button type="button" className="r-tl-row" aria-expanded={open} onClick={() => toggle(c.id)}>
        <span className="r-tl-time"><Time iso={c.at} rel /></span>
        <span className="r-tl-op">{op}</span>
        <span className="r-tl-what">{what}</span>
        <span className="r-tl-who">{c.source}</span>
      </button>
      {open ? (
        <div className="r-tl-body">
          <p className="r-quiet">By {actorText(c.actor)} through {c.source}, <Time iso={c.at} />.</p>
          {extra}
          <table className="r-diff-table">
            <tbody>
              {c.diff.filter((d) => !(c.entity === 'relationship' && ['from_ci', 'to_ci', 'type'].includes(d.field))).map((d, i) => (
                <tr key={i}>
                  <th scope="row">{fieldLabel(d.field)}</th>
                  <td>{d.old !== undefined ? <span className="diff-old">{show(d.old)}</span> : null}</td>
                  <td>{d.new !== undefined ? <span className="diff-new">{show(d.new)}</span> : null}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}
    </li>
  );
}

function OwnChanges({ host, data, filter }: { host: Host; data: Loaded; filter: ReactNode }) {
  const { ci, names } = data;
  const { data: history, error } = useLoad<Change[]>(host, '/cis/' + ci.id + '/history?limit=100');
  const { open, toggle } = useOpen();
  const show = useShow(names);
  const entries = history ? [...history].sort((a, b) => b.id - a.id) : [];

  const what = (c: Change): string => {
    if (c.entity === 'relationship') {
      const type = relEnd(c, 'type');
      const other = [relEnd(c, 'from_ci'), relEnd(c, 'to_ci')].find((x) => x !== undefined && x !== ci.id);
      return 'relationship ' + words(String(type ?? '')) + (other ? ' with ' + show(other) : '');
    }
    return fieldsText(c);
  };
  return (
    <Card title="Changes" count={entries.length}>
      <div className="filters">{filter}</div>
      {error ? <ErrorBox error={error} /> : !history ? <p className="muted">Loading changes…</p> : entries.length === 0 ? (
        <p className="r-empty">No changes recorded.</p>
      ) : (
        <ol className="r-timeline">
          {entries.map((c) => (
            <Row key={c.id} c={c} open={open.has(c.id)} toggle={toggle} op={OP[c.op] || c.op} what={what(c)} show={show} />
          ))}
        </ol>
      )}
    </Card>
  );
}

function NearbyChanges({ host, data, filter }: { host: Host; data: Loaded; filter: ReactNode }) {
  const { ci } = data;
  const q = hashQuery();
  const [since, setSince] = useState(q.get('since') || '24h');
  const [around, setAround] = useState<Around>(q.get('around') === 'all' ? 'all' : 'causes');
  const [until, setUntil] = useState(q.get('until') || '');
  const params = new URLSearchParams({ since, around });
  if (until) params.set('until', until);
  const { data: res, error } = useLoad<ChangesAround>(host, '/cis/' + ci.id + '/changes?' + params);
  const { open, toggle } = useOpen();

  // Names for diffs and "reached from": every CI the page knows, and the
  // nearby ones (which may be past the page's snapshot).
  const names = useMemo(() => {
    const m = new Map<string, { name: string }>(data.names);
    for (const n of res?.cis || []) m.set(n.ci.id, n.ci);
    return m;
  }, [data.names, res]);
  const show = useShow(names);
  const near = useMemo(() => new Map((res?.cis || []).map((n) => [n.ci.id, n])), [res]);

  const windows = WINDOWS.some(([v]) => v === since) ? WINDOWS : [[since, since] as [string, string], ...WINDOWS];
  const set = (changes: Record<string, string>) => replaceParams(changes);
  const changes = res ? nearbyOnly(res.changes, ci.id) : [];
  const others = res ? res.cis.filter((n) => n.depth > 0).length : 0;
  const cisText = others + ' ' + plural(others, 'CI', 'CIs') + ' around it';

  const touched = (e: { touches: string[] }): NearbyCI[] =>
    e.touches.filter((id) => id !== ci.id).map((id) => near.get(id)).filter((n): n is NearbyCI => !!n);
  const what = (e: Change & { touches: string[] }): ReactNode => {
    const ns = touched(e);
    const summary = e.entity === 'relationship'
      ? show(relEnd(e, 'from_ci')) + ' ' + words(String(relEnd(e, 'type') ?? '')) + ' ' + show(relEnd(e, 'to_ci'))
      : e.op === 'update' ? fieldsText(e) : '';
    return (
      <>
        {ns.map((n, i) => (
          <span key={n.ci.id}>{i ? ', ' : ''}<strong>{n.ci.name}</strong> <span className="r-sub">({reachedText(n, names)})</span></span>
        ))}
        {summary ? <>{ns.length ? ' · ' : ''}{summary}</> : null}
      </>
    );
  };

  return (
    <Card title="Changes nearby" count={changes.length}>
      <div className="filters">
        {filter}
        <Segmented legend="Last" name="chg-since" value={since}
          onChange={(v) => { setSince(v); set({ since: v === '24h' ? '' : v }); }} options={windows} />
        <Segmented<Around> legend="Around" name="chg-around" value={around}
          onChange={(v) => { setAround(v); set({ around: v === 'causes' ? '' : v }); }}
          options={[['causes', 'causes'], ['all', 'any link']]} />
      </div>
      {until ? (
        <p className="r-quiet">
          Up to <Time iso={res?.until || until} />.{' '}
          <button type="button" className="link-btn" onClick={() => { setUntil(''); set({ until: '' }); }}>Show up to now</button>
        </p>
      ) : null}
      {error ? <ErrorBox error={error} /> : !res ? <p className="muted">Reading the change log…</p> : changes.length === 0 ? (
        <p className="r-empty">No changes on the {cisText} in this window.</p>
      ) : (
        <>
          <p className="r-summary">
            <strong>{changes.length}{res.truncated ? '+' : ''}</strong> {plural(changes.length, 'change', 'changes')} on
            the {cisText}. Upstream: its failure or change can reach this CI (its hypervisor, what it depends
            on); linked: a neighbour.
          </p>
          <ol className="r-timeline">
            {changes.map((e) => (
              <Row
                key={e.id}
                c={e}
                open={open.has(e.id)}
                toggle={toggle}
                op={OP[e.op] || e.op}
                what={what(e)}
                show={show}
                extra={(
                  <p className="r-quiet">
                    {touched(e).map((n, i) => (
                      <span key={n.ci.id}>{i ? ', ' : ''}<a href={'#/cis/' + n.ci.id}>{n.ci.name}</a> {n.ci.type}, {reachedText(n, names)}</span>
                    ))}
                  </p>
                )}
              />
            ))}
          </ol>
        </>
      )}
    </Card>
  );
}
