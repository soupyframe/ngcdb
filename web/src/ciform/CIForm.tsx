// SPDX-License-Identifier: AGPL-3.0-only

// The CI form: #/cis/new?type=<t>[&from=<id>&link=<rel>&dir=out|in] and
// #/cis/<id>/edit. It answers "what should this CI be?": its name, status,
// owner and tags, then the intended values its type's schema allows
// (x-ngcdb-kinds), one field each, chosen from the property's schema.
// Editing shows the attributes that have a value (or are identity keys)
// and folds the unset ones. Values are checked against the schema as you
// type; the server still decides, and its "key: message" errors show on
// their field.
//
// Saving an edit writes in this order: one POST of the changed values
// (the write most likely to be refused, and a refused batch writes
// nothing), a DELETE per cleared value, then one PATCH of the CI fields.
// Creating posts the CI, then its relationships (from the CI it was
// created from, and the "Runs on" pick); the CI exists either way, so a
// failed link is reported rather than undone. Everything is source "ui".
import { useEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react';
import type { Host } from '../host';
import { inSentence, kindsOf, orderedKeys, propsOf, schemaOf, typeLabel, type CIType, type RelType } from '../schema';
import { Value } from '../ui/Value';
import { Card, Crumbs, ErrorBox, Head } from '../ui/parts';
import type { CI } from '../ci/model';
import { words } from '../ci/model';
import { SchemaField } from './SchemaField';
import { Placement, applyPicks, nameKeyOf, type PlacementPick, type Service } from './Placement';
import { label as proposalLabel, type Proposal, type Proposals } from '../proposals/model';
import { effectiveOf, fillEmpty, type FormState } from './state';
import {
  deepEqual, draftOf, parseTags, problemsOfError, read, specOf, splitProblems, type Draft, type Spec,
} from './fields';

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const STATUSES = ['active', 'stale', 'retired', 'planned'];
export const UI_SOURCE = 'ui';

interface Loaded {
  types: CIType[];
  ci: CI | null;
  relTypes: RelType[];
  fromCI: CI | null;
  // proposal is the placement proposal the form was opened from (?proposal=KEY).
  proposal: Proposal | null;
}

export function CIFormPage({ host }: { host: Host }) {
  const id = host.id;
  const [data, setData] = useState<Loaded | null>(null);
  const [error, setError] = useState<unknown>(null);
  const fromId = id ? '' : host.query.get('from') || '';
  const proposalKey = id ? '' : host.query.get('proposal') || '';

  useEffect(() => {
    if (id && !UUID_RE.test(id)) return;
    Promise.all([
      host.api<CIType[]>('/types'),
      id ? host.api<CI>('/cis/' + id) : Promise.resolve(null),
      id ? Promise.resolve([] as RelType[]) : host.api<RelType[]>('/relationship-types').catch(() => [] as RelType[]),
      UUID_RE.test(fromId) ? host.api<CI>('/cis/' + fromId).catch(() => null) : Promise.resolve(null),
      proposalKey ? host.api<Proposals>('/proposals').then((p) => p.proposals.find((x) => x.key === proposalKey) || null, () => null) : Promise.resolve(null),
    ]).then(([types, ci, relTypes, fromCI, proposal]) => {
      types.sort((a, b) => a.name.localeCompare(b.name));
      setData({ types, ci, relTypes, fromCI, proposal });
    }).catch(setError);
  }, [host, id, fromId, proposalKey]);

  useEffect(() => { if (data) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus(); }, [data]);

  if (id && !UUID_RE.test(id)) {
    return (
      <div className="r-page">
        <Head title="Not a CI id" />
        <p><a href="#/cis">Back to the CI list</a></p>
      </div>
    );
  }
  if (error) return <ErrorBox error={error} />;
  if (!data) return <p className="muted">Loading…</p>;
  const typeName = data.ci ? data.ci.type : host.query.get('type') || '';
  const type = data.types.find((t) => t.name === typeName);
  if (!data.ci && !type) return <TypePicker types={data.types} asked={typeName} />;
  return <CIForm host={host} type={type!} data={data} />;
}

// TypePicker is #/cis/new without a type: the form depends on it.
function TypePicker({ types, asked }: { types: CIType[]; asked: string }) {
  useEffect(() => { document.title = 'New CI · ngcdb'; }, []);
  return (
    <div className="r-page r-ciform">
      <Crumbs trail={[['CIs', '#/cis'], ['New', null]]} />
      <Head title="New CI" sub="Choose its type." />
      {asked ? <div className="error-box" role="alert">There is no type named "{asked}".</div> : null}
      {types.length === 0 ? (
        <p className="r-empty">No types yet. Apply a schema pack: <code>ngcdbctl schema apply schema-packs/infra</code></p>
      ) : (
        <Card>
          <ul className="r-type-picker">
            {types.map((t) => (
              <li key={t.name}>
                <a href={'#/cis/new?type=' + encodeURIComponent(t.name)}>{typeLabel(t)}</a>
                {t.display_name && t.display_name !== t.name ? <span className="r-sub mono"> {t.name}</span> : null}
                {t.description ? <div className="r-sub">{t.description}</div> : null}
              </li>
            ))}
          </ul>
        </Card>
      )}
    </div>
  );
}

interface Field {
  spec: Spec;
  original?: { value: unknown; source: string };
  badge?: ReactNode;
  note?: ReactNode;
  // Shown before "N unset" is opened (editing only).
  prominent: boolean;
}

// Link is the relationship a new CI gets to the CI it was created from.
interface Link {
  label: string;
  notice: ReactNode;
  edge(newId: string): { type: string; from_ci: string; to_ci: string };
}

// linkOnCreate reads ?from=&link=&dir=: relName read from from's side
// (dir "out": from is the from end). null if the relationship type
// doesn't allow these ends.
function linkOnCreate(from: CI, relName: string, dir: string, type: CIType, relTypes: RelType[]): Link | null {
  const rt = relTypes.find((r) => r.name === relName);
  if (!rt || (dir !== 'out' && dir !== 'in')) return null;
  const allows = (list: string[] | undefined, t: string) => !list || list.length === 0 || list.includes(t);
  const out = dir === 'out';
  if (!allows(out ? rt.from_types : rt.to_types, from.type) || !allows(out ? rt.to_types : rt.from_types, type.name)) return null;
  const verb = out ? rt.name : rt.inverse_name || rt.name + ' (inverse)';
  return {
    label: from.name + ' ' + words(verb),
    notice: <>Once created, <a href={'#/cis/' + from.id}>{from.name}</a> {words(verb)} this {inSentence(typeLabel(type))} (an intended relationship).</>,
    edge: (newId) => ({ type: rt.name, from_ci: out ? from.id : newId, to_ci: out ? newId : from.id }),
  };
}

function CIForm({ host, type, data }: { host: Host; type: CIType; data: Loaded }) {
  const { ci, relTypes, fromCI } = data;
  // A proposal for this type, so the form is filled from its service and
  // the new CI is placed on each of its hosts.
  const proposal = !ci && data.proposal && data.proposal.type === type.name ? data.proposal : null;
  const schema = schemaOf(type);
  const props = propsOf(type);
  const attrs = ci?.attributes || {};

  // Every property that takes intended values, plus intended values stored
  // under keys the schema doesn't list (additionalProperties), as JSON.
  const fields = useMemo<Field[]>(() => {
    const editable = Object.keys(props).filter((k) => kindsOf(props[k]).includes('intended'));
    const extra = Object.keys(attrs).filter((k) => !props[k] && attrs[k].intended);
    const ident = type.identity_keys || [];
    return orderedKeys(type, [...editable, ...extra]).map((k) => {
      const cur = attrs[k]?.intended;
      const others = (attrs[k]?.other_sources || []).filter((o) => o.kind === 'intended');
      const obs = attrs[k]?.observed;
      const bits: ReactNode[] = [];
      if (obs) bits.push(<span key="o">observed <Value v={obs.value} p={props[k]} /> <span className="r-sub">({obs.source})</span></span>);
      if (cur && cur.source !== UI_SOURCE) bits.push(<span key="s" title={'Saving a change records it as source ' + UI_SOURCE}>set by {cur.source}</span>);
      if (others.length) bits.push(<span key="x" title="Clearing this value shows theirs">{others.length} other source{others.length === 1 ? '' : 's'}</span>);
      return {
        spec: specOf(schema, k, props[k] || {}, cur?.value),
        original: cur ? { value: cur.value, source: cur.source } : undefined,
        badge: ident.includes(k) ? <span className="r-tag">identity</span> : !props[k] ? <span className="r-tag r-tag-warn">not in schema</span> : null,
        note: bits.length ? bits.reduce<ReactNode[]>((acc, b, i) => (i ? [...acc, ' · ', b] : [b]), []) : null,
        prominent: !ci || !!cur || !!obs || ident.includes(k),
      };
    });
  }, [type, ci]);
  const specByKey = useMemo(() => new Map(fields.map((f) => [f.spec.key, f.spec])), [fields]);
  const observedOnly = Object.keys(props).filter((k) => !kindsOf(props[k]).includes('intended')).sort();

  const link = !ci && fromCI ? linkOnCreate(fromCI, host.query.get('link') || '', host.query.get('dir') || '', type, relTypes) : null;
  const [f, setF] = useState<FormState>(() => {
    let s: FormState = {
      name: ci?.name || '',
      status: ci?.status || 'active',
      owner: ci?.owner || '',
      tags: (ci?.tags || []).join(', '),
      drafts: Object.fromEntries(fields.map((x) => [x.spec.key, draftOf(x.spec, x.original?.value)])),
      auto: {},
      autoName: '',
    };
    // Created from another CI: it takes that CI's environment.
    if (link && fromCI) s = fillEmpty(s, specByKey, 'environment', effectiveOf(fromCI, 'environment'));
    if (proposal) {
      const envs = [...new Set(proposal.hosts.map((h) => JSON.stringify(h.environment ?? null)))];
      s = applyPicks(s, specByKey, nameKeyOf(schema, specByKey), proposal.hosts.map((h) => h.entry as Service),
        envs.length === 1 ? proposal.hosts[0].environment : undefined);
    }
    return s;
  });
  const [serverErrors, setServerErrors] = useState<Map<string, string>>(new Map());
  const [summary, setSummary] = useState<{ title: string; items: string[] } | null>(null);
  const [busy, setBusy] = useState(false);
  const [showUnset, setShowUnset] = useState(false);
  const placement = useRef<PlacementPick | null>(null);
  const errRef = useRef<HTMLDivElement>(null);

  useEffect(() => { document.title = (ci ? 'Edit ' + ci.name : 'New ' + typeLabel(type)) + ' · ngcdb'; }, [ci, type]);
  useEffect(() => { if (summary) errRef.current?.focus(); }, [summary]);

  const setDraft = (k: string, d: Draft) => {
    setF((p) => ({ ...p, drafts: { ...p.drafts, [k]: d } }));
    if (serverErrors.has(k)) setServerErrors((m) => { const n = new Map(m); n.delete(k); return n; });
  };

  const show = (title: string, problems: string[]) => {
    const { general, byKey } = splitProblems(problems, new Set(['name', ...specByKey.keys()]));
    setServerErrors(new Map([...byKey].map(([k, v]) => [k, v.join('; ')])));
    setSummary({ title, items: [...general, ...[...byKey].map(([k, v]) => k + ': ' + v.join('; '))] });
    if ([...byKey.keys()].some((k) => !fields.find((x) => x.spec.key === k)?.prominent)) setShowUnset(true);
  };

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    setSummary(null);
    setServerErrors(new Map());
    const problems: string[] = [];
    const name = f.name.trim();
    if (!name) problems.push('name: a CI needs a name');
    const values: Record<string, unknown> = {};
    const cleared: string[] = [];
    for (const x of fields) {
      let v: unknown;
      try { v = read(x.spec, f.drafts[x.spec.key]); } catch (e) { problems.push(x.spec.key + ': ' + (e as Error).message); continue; }
      const orig = x.original;
      if (v === undefined) { if (orig) cleared.push(x.spec.key); } else if (!orig || !deepEqual(v, orig.value)) values[x.spec.key] = v;
    }
    if (problems.length) { show('Fix these before saving:', problems); return; }

    setBusy(true);
    const tags = parseTags(f.tags);
    const owner = f.owner.trim();
    if (!ci) {
      let created: CI;
      try {
        created = await host.api<CI>('/cis', { method: 'POST', body: { type: type.name, name, status: f.status, owner, tags, intended: values, source: UI_SOURCE } });
      } catch (e) {
        setBusy(false);
        show('Not created:', problemsOfError(e));
        return;
      }
      const edges: { label: string; body: { type: string; from_ci: string; to_ci: string } }[] = [];
      if (link) edges.push({ label: link.label, body: link.edge(created.id) });
      const pick = placement.current;
      if (pick) edges.push({ label: words(pick.rel) + ' ' + pick.hostName, body: { type: pick.rel, from_ci: created.id, to_ci: pick.hostId } });
      for (const h of proposal?.hosts || []) {
        edges.push({ label: words(proposal!.relationship) + ' ' + h.name, body: { type: proposal!.relationship, from_ci: created.id, to_ci: h.id } });
      }
      const notLinked: string[] = [];
      for (const { label, body } of edges) {
        try {
          await host.api('/relationships', { method: 'POST', body: { ...body, kind: 'intended', source: UI_SOURCE } });
        } catch (e) {
          notLinked.push(label + ' (' + problemsOfError(e).join('; ') + ')');
        }
      }
      host.changed();
      host.go('#/cis/' + created.id, 'Created ' + created.name + (edges.length > notLinked.length ? ' and linked it' : '') + '.'
        + (notLinked.length ? ' Not linked: ' + notLinked.join(', ') + '.' : ''));
      return;
    }

    const patch: Record<string, unknown> = {};
    if (name !== ci.name) patch.name = name;
    if (f.status !== ci.status) patch.status = f.status;
    if (owner !== (ci.owner || '')) patch.owner = owner;
    if (!deepEqual(tags, ci.tags || [])) patch.tags = tags;
    const total = Object.keys(values).length + cleared.length + Object.keys(patch).length;
    let done = 0;
    try {
      if (Object.keys(values).length) {
        await host.api('/cis/' + ci.id + '/attributes', { method: 'POST', body: { kind: 'intended', source: UI_SOURCE, values } });
        done += Object.keys(values).length;
      }
      for (const k of cleared) {
        const q = new URLSearchParams({ kind: 'intended', source: fields.find((x) => x.spec.key === k)!.original!.source });
        await host.api('/cis/' + ci.id + '/attributes/' + encodeURIComponent(k) + '?' + q, { method: 'DELETE' });
        done++;
      }
      if (Object.keys(patch).length) {
        await host.api('/cis/' + ci.id, { method: 'PATCH', body: { ...patch, source: UI_SOURCE } });
        done += Object.keys(patch).length;
      }
    } catch (e) {
      setBusy(false);
      if (done) host.changed();
      show(done
        ? 'Saved ' + done + ' of ' + total + ' changes, then stopped (reload to see what was stored):'
        : 'Not saved:', problemsOfError(e));
      return;
    }
    if (done) host.changed();
    host.go('#/cis/' + ci.id, done ? 'Saved ' + done + ' change' + (done === 1 ? '' : 's') + '.' : 'Nothing changed.');
  };

  const back = ci ? '#/cis/' + ci.id : proposal ? '#/proposals?sel=' + encodeURIComponent(proposal.key) : link && fromCI ? '#/cis/' + fromCI.id + '?at=relationships' : '#/cis?type=' + encodeURIComponent(type.name);
  const visible = fields.filter((x) => showUnset || x.prominent);
  const folded = fields.length - visible.length;
  const nameErr = serverErrors.get('name');
  return (
    <div className="r-page r-ciform">
      <Crumbs trail={[
        ['CIs', '#/cis'],
        [typeLabel(type), '#/cis?type=' + encodeURIComponent(type.name)],
        ...(ci ? [[ci.name, '#/cis/' + ci.id], ['Edit', null]] as [string, string | null][] : [['New', null]] as [string, string | null][]),
      ]} />
      <Head
        title={ci ? 'Edit ' + ci.name : 'New ' + inSentence(typeLabel(type))}
        sub={<><a href={'#/types/' + encodeURIComponent(type.name)}>{typeLabel(type)}</a> · intended values; observed ones come from collectors</>}
      />
      <form className="r-form" noValidate onSubmit={submit}>
        {summary ? (
          <div className="error-box" role="alert" tabIndex={-1} ref={errRef}>
            <strong>{summary.title}</strong>
            <ul>{summary.items.map((p, i) => <li key={i}>{p}</li>)}</ul>
          </div>
        ) : null}
        {link ? <p className="r-notice">{link.notice}</p> : null}
        {proposal ? (
          <p className="r-notice">
            Filled in from {proposalLabel(proposal)} as the agents report it. Once created, it gets an intended {words(proposal.relationship)} relationship to{' '}
            {proposal.hosts.map((h, i) => <span key={h.id}>{i ? (i === proposal.hosts.length - 1 ? ' and ' : ', ') : ''}<a href={'#/cis/' + h.id}>{h.name}</a></span>)}
            .
          </p>
        ) : null}
        {!ci && !proposal ? (
          <Placement
            host={host}
            schema={schema}
            relTypes={relTypes}
            specByKey={specByKey}
            setForm={setF}
            onPick={(p) => { placement.current = p; }}
          />
        ) : null}
        <Card title="CI">
          <div className="form-grid">
            <div className="field form-field">
              <label htmlFor="ci-name">Name</label>
              <input
                id="ci-name"
                type="text"
                required
                autoComplete="off"
                spellCheck={false}
                value={f.name}
                aria-invalid={nameErr ? true : undefined}
                aria-describedby={nameErr ? 'ci-name-err' : undefined}
                onChange={(e) => { const v = e.target.value; setF((p) => ({ ...p, name: v })); setServerErrors((m) => { const n = new Map(m); n.delete('name'); return n; }); }}
              />
              {nameErr ? <div id="ci-name-err" className="field-error">{nameErr}</div> : null}
            </div>
            <div className="field form-field">
              <label htmlFor="ci-status">Status</label>
              <select id="ci-status" value={f.status} onChange={(e) => { const v = e.target.value; setF((p) => ({ ...p, status: v })); }}>
                {STATUSES.map((s) => <option key={s} value={s}>{s}</option>)}
              </select>
              {f.status === 'retired' ? <div className="help">Kept with its history, but out of the inventory.</div> : null}
            </div>
            <div className="field form-field">
              <label htmlFor="ci-owner">Owner</label>
              <input id="ci-owner" type="text" autoComplete="off" value={f.owner} onChange={(e) => { const v = e.target.value; setF((p) => ({ ...p, owner: v })); }} />
            </div>
            <div className="field form-field">
              <label htmlFor="ci-tags">Tags</label>
              <input id="ci-tags" type="text" autoComplete="off" spellCheck={false} placeholder="comma or space separated" value={f.tags} onChange={(e) => { const v = e.target.value; setF((p) => ({ ...p, tags: v })); }} />
            </div>
          </div>
        </Card>
        <Card title="Attributes" count={fields.length}>
          {fields.length === 0 ? <p className="r-empty">This type has no attributes that take intended values.</p> : (
            <div className="form-grid">
              {visible.map((x) => (
                <SchemaField
                  key={x.spec.key}
                  spec={x.spec}
                  draft={f.drafts[x.spec.key]}
                  onChange={(d) => setDraft(x.spec.key, d)}
                  error={serverErrors.get(x.spec.key)}
                  badge={x.badge}
                  note={x.note}
                />
              ))}
            </div>
          )}
          {folded ? (
            <button type="button" className="link-btn r-unset-toggle" onClick={() => setShowUnset(true)}>
              {folded} unset attribute{folded === 1 ? '' : 's'}: set one
            </button>
          ) : null}
          {observedOnly.length ? <p className="r-quiet">Observed only: {observedOnly.join(', ')}.</p> : null}
        </Card>
        <div className="form-actions">
          <button type="submit" className="btn btn-primary" disabled={busy}>{busy ? 'Saving…' : ci ? 'Save changes' : 'Create CI'}</button>
          <a className="btn" href={back}>Cancel</a>
        </div>
      </form>
    </div>
  );
}
