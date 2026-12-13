// SPDX-License-Identifier: AGPL-3.0-only

// Proposed components (#/proposals?ci=&view=&sel=): services the hosts'
// agents report that no component claims, by name. Each is a new component
// (Create: the form filled from the service, linked to every host listed),
// more hosts of an existing one (Add: an intended relationship per host),
// or not a component at all: dismissed everywhere (several at once, ticked
// in the list), on one host, or by a pattern ("Microsoft Defender*") that
// hides every service it matches on every host, now and later. Dismissed
// ones are listed apart and can be proposed again. Nothing here knows a CI
// type: what is proposed comes from the server (x-ngcdb-placed-via).
import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { Explorer, type Column } from '../Explorer';
import { Segmented, Time } from '../format';
import { replaceParams, type Host } from '../host';
import { Card, Count, ErrorBox, Head } from '../ui/parts';
import { useNames } from '../ipam/parts';
import { words } from '../ci/model';
import { UI_SOURCE } from '../ciform/CIForm';
import {
  QUEUE, componentLabel, describeKey, isPattern, label, matches, newHref, offers, patternProblem, suggestPattern,
  type Dismissal, type Offer, type Proposal, type Proposals as Answer,
} from './model';

export const PROPOSALS_SUB = 'Services the agents see on hosts that no component claims yet';

type View = 'open' | 'dismissed';
const VIEWS: [View, string][] = [['open', 'Proposed'], ['dismissed', 'Dismissed']];
const MATCH_SHOWN = 12;

export function Proposals({ host }: { host: Host }) {
  const ci = host.query.get('ci') || '';
  const [view, setView] = useState<View>(host.query.get('view') === 'dismissed' ? 'dismissed' : 'open');
  const [answer, setAnswer] = useState<Answer | null>(null);
  const [dismissals, setDismissals] = useState<Dismissal[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [notice, setNotice] = useState('');
  const [hostName, setHostName] = useState('');
  // After an action the list is read again and the first row shown: the
  // chosen one may be gone.
  const [round, setRound] = useState(0);
  // Keys of the proposals ticked in the list.
  const [ticked, setTicked] = useState<Set<string>>(new Set());
  // The pattern being written, or null when the form is closed.
  const [pattern, setPattern] = useState<string | null>(null);
  const names = useNames(host);

  const load = useCallback(() => {
    setError(null);
    host.api<Answer>('/proposals' + (ci ? '?ci=' + encodeURIComponent(ci) : '')).then(setAnswer, setError);
    host.api<Dismissal[]>('/dismissals?queue=' + QUEUE).then((d) => setDismissals(d || []), setError);
  }, [host, ci]);
  useEffect(() => { document.title = 'Proposed components · ngcdb'; load(); }, [load]);
  useEffect(() => {
    if (ci) host.api<{ name: string }>('/cis/' + ci).then((c) => setHostName(c.name), () => setHostName(''));
  }, [host, ci]);
  useEffect(() => {
    if (answer) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
  }, [answer !== null]);

  const rows = answer?.proposals || [];
  const choose = (v: View) => {
    setView(v);
    replaceParams({ view: v === 'open' ? '' : v, sel: '' });
  };
  const done = (msg: string) => {
    setNotice(msg);
    replaceParams({ sel: '' });
    setRound((n) => n + 1);
    setTicked(new Set());
    setPattern(null);
    host.changed();
    load();
  };
  const fail = (e: unknown) => setError(e);
  const post = (key: string, ciId?: string, note?: string) =>
    host.api('/dismissals', { method: 'POST', body: { queue: QUEUE, key, ci_id: ciId, note: note || undefined, source: UI_SOURCE } });

  const dismiss = async (key: string, what: string, ciId?: string) => {
    if (!(await host.ask({
      title: 'Dismiss ' + what + '?',
      body: 'It is no longer proposed. Dismissed proposals are listed under Dismissed, where you can propose them again.',
      confirmLabel: 'Dismiss',
    }))) return;
    try {
      await post(key, ciId);
      done('Dismissed ' + what + '.');
    } catch (e) { fail(e); }
  };
  const dismissTicked = async () => {
    const list = rows.filter((p) => ticked.has(p.key));
    if (!list.length || !(await host.ask({
      title: 'Dismiss ' + list.length + ' service' + (list.length === 1 ? '' : 's') + ' everywhere?',
      body: list.map(label).join(', ') + '. They are no longer proposed on any host; Dismissed lists them, where you can propose them again.',
      confirmLabel: 'Dismiss',
    }))) return;
    const failed: string[] = [];
    for (const p of list) {
      try { await post(p.key); } catch (e) { failed.push(label(p) + ' (' + (e as Error).message + ')'); }
    }
    const n = list.length - failed.length;
    done((n ? 'Dismissed ' + n + ' service' + (n === 1 ? '' : 's') + ' everywhere.' : '') + (failed.length ? ' Not dismissed: ' + failed.join(', ') + '.' : ''));
  };
  const dismissPattern = async (typ: string, pat: string, note: string) => {
    try {
      await post(typ + '/' + pat.trim(), undefined, note);
      done('Dismissed everything matching ' + pat.trim() + ', on every host.');
    } catch (e) { fail(e); }
  };
  const addTo = async (p: Proposal, o: Offer) => {
    const failed: string[] = [];
    for (const h of o.hosts) {
      try {
        await host.api('/relationships', { method: 'POST', body: { type: p.relationship, from_ci: o.component.id, to_ci: h.id, kind: 'intended', source: UI_SOURCE } });
      } catch (e) { failed.push(h.name + ' (' + (e as Error).message + ')'); }
    }
    const n = o.hosts.length - failed.length;
    done((n ? o.label + ' ' + words(p.relationship) + ' ' + (n === 1 ? o.hosts[0].name : n + ' more hosts') + '.' : '')
      + (failed.length ? ' Not linked: ' + failed.join(', ') + '.' : ''));
  };
  const undo = async (d: Dismissal) => {
    try {
      await host.api('/dismissals/' + d.id + '?source=' + UI_SOURCE, { method: 'DELETE' });
      done('Proposed again: ' + describeKey(d.key).name + '.');
    } catch (e) { fail(e); }
  };

  const tick = (key: string, on: boolean) => setTicked((s) => {
    const n = new Set(s);
    if (on) n.add(key); else n.delete(key);
    return n;
  });
  const allTicked = rows.length > 0 && rows.every((p) => ticked.has(p.key));
  const columns: Column<Proposal>[] = [
    {
      label: 'Select',
      className: 'r-tick',
      cell: (p) => (
        <input type="checkbox" checked={ticked.has(p.key)} aria-label={'Select ' + label(p)}
          onChange={(e) => tick(p.key, e.target.checked)} />
      ),
    },
    { label: 'Service', cell: (p) => <>{label(p)}{p.display_name && p.display_name !== p.name ? <span className="r-sub mono"> {p.name}</span> : null}</> },
    { label: 'Process', cell: (p) => <span className="mono">{p.process || ''}</span> },
    { label: 'Hosts', num: true, cell: (p) => String(p.hosts.length) },
    { label: 'Proposed', cell: (p) => (p.components.length ? 'More hosts of ' + p.components.map((c) => componentLabel(p, c)).join(' or ') : 'New component') },
  ];

  return (
    <div className="r-page r-proposals">
      <Head
        title={ci && hostName ? 'Proposed components on ' + hostName : 'Proposed components'}
        sub={<>{PROPOSALS_SUB}{ci ? <> · <a href="#/proposals">all hosts</a></> : null}</>}
        primary={view === 'open' && rows.length > 0 && pattern === null
          ? <button type="button" className="btn" onClick={() => setPattern('')}>Dismiss a pattern…</button> : null}
      />
      <Segmented legend="Show" name="proposal-view" options={VIEWS} value={view} onChange={choose} />
      {notice ? <p className="r-notice" role="status">{notice}</p> : null}
      {error ? <ErrorBox error={error} /> : null}
      {view === 'open' && pattern !== null ? (
        <PatternForm rows={rows} initial={pattern} onCancel={() => setPattern(null)} onDismiss={dismissPattern} />
      ) : null}
      {view === 'dismissed' ? (
        <Dismissed rows={dismissals} undo={undo} names={names} />
      ) : !answer ? (
        <p className="loading" role="status">Loading proposals…</p>
      ) : rows.length === 0 ? (
        <p className="r-empty">
          Nothing to propose: every service the agents report belongs to a component{answer.dismissed ? ' or was dismissed' : ''}.
          {' '}Hosts report services once ngcdb-agent runs on them (<a href="#/hosts/new">Add a host</a>).
        </p>
      ) : (
        <>
          <div className="r-tick-bar">
            <label>
              <input type="checkbox" checked={allTicked} onChange={(e) => setTicked(e.target.checked ? new Set(rows.map((p) => p.key)) : new Set())} />
              {' '}Select all
            </label>
            {ticked.size ? (
              <>
                <span className="r-sub">{ticked.size} selected</span>
                <button type="button" className="btn btn-small" onClick={dismissTicked}>Dismiss {ticked.size} everywhere</button>
                <button type="button" className="link-btn" onClick={() => setTicked(new Set())}>Clear</button>
              </>
            ) : null}
          </div>
          <Explorer
            key={round}
            host={host}
            caption="Proposed components"
            rows={rows}
            columns={columns}
            rowKey={(p) => p.key}
            preview={(p) => <Preview p={p} addTo={addTo} dismiss={dismiss} similar={() => setPattern(suggestPattern(p))} />}
            selected={round ? '' : host.query.get('sel') || ''}
          />
        </>
      )}
    </div>
  );
}

// PatternForm writes a pattern dismissal and shows, as it is typed, which
// of the proposals listed it would hide.
function PatternForm({ rows, initial, onCancel, onDismiss }: {
  rows: Proposal[];
  initial: string;
  onCancel(): void;
  onDismiss(type: string, pattern: string, note: string): void;
}) {
  const types = [...new Set(rows.map((p) => p.type))].sort();
  const [typ, setTyp] = useState(types[0] || '');
  const [pat, setPat] = useState(initial);
  const [note, setNote] = useState('');
  const [tried, setTried] = useState(false);
  useEffect(() => { setPat(initial); }, [initial]);
  const problem = patternProblem(pat);
  const hit = problem ? [] : rows.filter((p) => p.type === typ && matches(pat, p));
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setTried(true);
    if (!problem) onDismiss(typ, pat, note);
  };
  return (
    <Card title="Dismiss a pattern">
      <form className="r-form r-pattern-form" noValidate onSubmit={submit}>
        <p className="r-quiet">
          Hides every service whose name or display name matches, ignoring case, on every host, including hosts added later.
          {' '}<span className="mono">*</span> matches anything: <span className="mono">Microsoft Defender*</span>,
          {' '}<span className="mono">GoogleUpdater*</span>, <span className="mono">*Anti-Cheat*</span>.
        </p>
        <div className="form-grid">
          {types.length > 1 ? (
            <div className="field form-field">
              <label htmlFor="pat-type">Proposed as</label>
              <select id="pat-type" value={typ} onChange={(e) => setTyp(e.target.value)}>
                {types.map((t) => <option key={t} value={t}>{t}</option>)}
              </select>
            </div>
          ) : null}
          <div className="field form-field">
            <label htmlFor="pat-text">Pattern</label>
            <input id="pat-text" type="text" autoComplete="off" spellCheck={false} value={pat} autoFocus
              aria-invalid={tried && problem ? true : undefined} aria-describedby="pat-help"
              onChange={(e) => setPat(e.target.value)} />
            <div id="pat-help" className={tried && problem ? 'field-error' : 'help'}>
              {problem || (hit.length === 1 ? 'Hides 1 service listed now.' : 'Hides ' + hit.length + ' services listed now.')}
            </div>
          </div>
          <div className="field form-field">
            <label htmlFor="pat-note">Note <span className="r-sub">optional</span></label>
            <input id="pat-note" type="text" autoComplete="off" value={note} placeholder="Why, for whoever reads Dismissed"
              onChange={(e) => setNote(e.target.value)} />
          </div>
        </div>
        {hit.length ? (
          <ul className="r-pattern-hits" aria-label="Services it hides">
            {hit.slice(0, MATCH_SHOWN).map((p) => (
              <li key={p.key}>{label(p)} <span className="r-sub">{p.hosts.length === 1 ? p.hosts[0].name : p.hosts.length + ' hosts'}</span></li>
            ))}
            {hit.length > MATCH_SHOWN ? <li className="r-sub">and {hit.length - MATCH_SHOWN} more</li> : null}
          </ul>
        ) : null}
        <div className="form-actions">
          <button type="submit" className="btn btn-primary">Dismiss the pattern</button>
          <button type="button" className="btn" onClick={onCancel}>Cancel</button>
        </div>
      </form>
    </Card>
  );
}

function Preview({ p, addTo, dismiss, similar }: {
  p: Proposal;
  addTo(p: Proposal, o: Offer): void;
  dismiss(key: string, what: string, ciId?: string): void;
  similar(): void;
}) {
  const first = p.hosts[0]?.entry || {};
  const facts: [string, string][] = [];
  const ports = [...new Set(p.hosts.flatMap((h) => (Array.isArray(h.entry.listen_ports) ? h.entry.listen_ports as number[] : [])))].sort((a, b) => a - b);
  if (p.process) facts.push(['Process', p.process]);
  if (ports.length) facts.push(['Ports', ports.join(', ')]);
  for (const k of ['product', 'package'] as const) if (typeof first[k] === 'string') facts.push([k[0].toUpperCase() + k.slice(1), first[k] as string]);
  return (
    <div className="r-pv" key={p.key}>
      <h2 className="r-pv-name">{label(p)}</h2>
      <div className="r-pv-actions">
        {offers(p).map((o) => (
          <button key={o.component.id} type="button" className="btn btn-primary btn-small" onClick={() => addTo(p, o)}
            title={o.hosts.length > 1 ? o.hosts.map((h) => h.name).join(', ') : undefined}>
            Add {o.hosts.length === 1 ? o.hosts[0].name : o.hosts.length + ' hosts'} to {o.label}
          </button>
        ))}
        <a className={'btn btn-small' + (p.components.length ? '' : ' btn-primary')} href={newHref(p)}>Create component</a>
        <button type="button" className="btn btn-small btn-quiet" onClick={() => dismiss(p.key, label(p) + ' everywhere')}>Dismiss everywhere</button>
        <button type="button" className="btn btn-small btn-quiet" onClick={similar}>Dismiss similar…</button>
      </div>
      {p.components.length ? (
        <p className="r-quiet">
          {p.components.map((c, i) => <span key={c.id}>{i ? ' or ' : ''}<a href={'#/cis/' + c.id}>{componentLabel(p, c)}</a></span>)}
          {' '}is known by this name on other hosts: {p.hosts.length === 1 ? p.hosts[0].name + ' may be one more of its hosts' : 'these may be more of its hosts'}.
        </p>
      ) : null}
      {facts.length ? (
        <dl className="kv">{facts.flatMap(([k, v]) => [<dt key={k + ':k'}>{k}</dt>, <dd key={k + ':v'}>{v}</dd>])}</dl>
      ) : null}
      <h3 className="r-pv-h">Hosts<Count n={p.hosts.length} /></h3>
      <ul className="r-proposal-hosts">
        {p.hosts.map((h) => {
          const sub = [h.entry.state, h.entry.version, typeof h.environment === 'string' ? h.environment : ''].filter(Boolean).join(' · ');
          return (
            <li key={h.id}>
              <a href={'#/cis/' + h.id}>{h.name}</a> <span className="r-sub">{h.type}{sub ? ' · ' + sub : ''}</span>
              <button type="button" className="link-btn" onClick={() => dismiss(h.key, label(p) + ' on ' + h.name, h.id)}>Not here</button>
            </li>
          );
        })}
      </ul>
    </div>
  );
}

function Dismissed({ rows, undo, names }: { rows: Dismissal[] | null; undo(d: Dismissal): void; names: Map<string, { name: string }> | null }) {
  if (!rows) return <p className="loading" role="status">Loading dismissals…</p>;
  if (!rows.length) return <p className="r-empty">Nothing dismissed.</p>;
  // Patterns first: they hide the most.
  const sorted = [...rows].sort((a, b) => Number(isPattern(describeKey(b.key).name)) - Number(isPattern(describeKey(a.key).name)));
  return (
    <table className="r-table">
      <caption className="visually-hidden">Dismissed proposals</caption>
      <thead><tr><th>Service</th><th>Where</th><th>By</th><th>When</th><th><span className="visually-hidden">Actions</span></th></tr></thead>
      <tbody>
        {sorted.map((d) => {
          const k = describeKey(d.key);
          const pat = isPattern(k.name);
          return (
            <tr key={d.id}>
              <td>
                <span className="mono">{k.name}</span>{pat ? <span className="r-tag"> pattern</span> : null}
                {d.note ? <div className="r-sub">{d.note}</div> : null}
              </td>
              <td>{k.host ? <a href={'#/cis/' + k.host}>{names?.get(k.host)?.name || 'one host'}</a> : pat ? 'every match, every host' : 'everywhere'}</td>
              <td>{d.actor}</td>
              <td><Time iso={d.created_at} rel /></td>
              <td><button type="button" className="link-btn" onClick={() => undo(d)}>Propose again</button></td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}
