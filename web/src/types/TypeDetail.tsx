// SPDX-License-Identifier: AGPL-3.0-only

// One CI type (#/types/<name>): its attributes, which kinds each takes and
// how drift is checked, and the relationship types it can have.
import { useEffect, useState } from 'react';
import type { Host } from '../host';
import { Time } from '../format';
import { kindsOf, labelOf, orderedKeys, propsOf, resolve, schemaOf, typeLabel, typeSummary, type CIType, type RelType, type Schema } from '../schema';
import { Card, Crumbs, ErrorBox, Facts, Head } from '../ui/parts';

function constraints(root: Schema, p: Schema): string[] {
  const out: string[] = [];
  const show = (v: unknown) => (typeof v === 'string' ? v : JSON.stringify(v));
  const withLabel = (s: Schema, v: unknown) => show(v) + (labelOf(s, v) ? ' (' + labelOf(s, v) + ')' : '');
  if (Array.isArray(p.enum)) out.push('one of ' + p.enum.map((v) => withLabel(p, v)).join(', '));
  if (p.const !== undefined) out.push('const ' + show(p.const));
  if (p.pattern) out.push('pattern ' + show(p.pattern));
  for (const k of ['minimum', 'maximum', 'exclusiveMinimum', 'exclusiveMaximum', 'minLength', 'maxLength', 'minItems', 'maxItems']) {
    if (p[k] !== undefined) out.push(k + ' ' + show(p[k]));
  }
  if (p.uniqueItems) out.push('unique items');
  if (p.items) {
    const it = resolve(root, p.items);
    if (it.pattern) out.push('items match ' + show(it.pattern));
    if (Array.isArray(it.enum)) out.push('items one of ' + it.enum.map((v) => withLabel(it, v)).join(', '));
  }
  return out;
}

function driftRule(key: string, p: Schema, props: Record<string, Schema>): string {
  const kinds = kindsOf(p);
  const how = p['x-ngcdb-compare'] === 'set' ? ', as a set' : p['x-ngcdb-compare'] === 'covers' ? ', intended covers observed' : p['x-ngcdb-compare'] === 'version' ? ', as versions' : '';
  const obsAs = p['x-ngcdb-observed-as'];
  if (typeof obsAs === 'string') return 'with observed ' + obsAs + how;
  const feeds = Object.entries(props).filter(([, q]) => q['x-ngcdb-observed-as'] === key).map(([k]) => k);
  if (feeds.length) return 'observed side of ' + feeds.join(', ');
  if (kinds.includes('intended') && kinds.includes('observed')) return 'intended vs observed' + how;
  return '—';
}

function additional(schema: Schema): string {
  const ap = schema.additionalProperties;
  if (ap === true) return 'allowed';
  if (ap && typeof ap === 'object') return 'allowed (' + typeSummary(schema, resolve(schema, ap)) + ')';
  return 'rejected';
}

export function TypeDetail({ host }: { host: Host }) {
  const name = host.id;
  const [t, setT] = useState<CIType | null>(null);
  const [rels, setRels] = useState<RelType[]>([]);
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    Promise.all([
      host.api<CIType>('/types/' + encodeURIComponent(name)),
      host.api<RelType[]>('/relationship-types').catch(() => [] as RelType[]),
    ]).then(([tt, rr]) => {
      setT(tt);
      setRels(rr);
      document.title = tt.name + ' · Types · ngcdb';
    }).catch(setError);
  }, [host, name]);
  useEffect(() => { if (t) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus(); }, [t]);

  if (error) return <ErrorBox error={error} />;
  if (!t) return <p className="muted">Loading type {name}…</p>;
  const schema = schemaOf(t);
  const props = propsOf(t);
  const keys = orderedKeys(t, Object.keys(props));
  const ident = t.identity_keys || [];
  const mine = rels.filter((r) => (r.from_types || []).includes(t.name) || (r.to_types || []).includes(t.name));

  return (
    <div className="r-page">
      <Crumbs trail={[['Types', '#/types'], [typeLabel(t), null]]} />
      <Head
        title={typeLabel(t)}
        sub={<><span className="mono">{t.name}</span>{t.description ? ' · ' + t.description : ''}</>}
        primary={<a className="btn btn-primary" href={'#/cis?type=' + encodeURIComponent(t.name)}>List CIs</a>}
      />
      <Facts facts={[
        { label: 'Identity', value: ident.join(', ') || '—' },
        { label: 'Version', value: String(t.version ?? '—') },
        { label: 'Unknown attributes', value: additional(schema) },
        { label: 'Updated', value: <Time iso={t.updated_at} rel /> },
      ]} />
      <Card title="Attributes" count={keys.length}>
        <div className="table-wrap">
          <table className="r-table">
            <thead>
              <tr>
                <th scope="col">Attribute</th>
                <th scope="col">Type</th>
                <th scope="col">Written as</th>
                <th scope="col">Drift check</th>
                <th scope="col">Constraints</th>
              </tr>
            </thead>
            <tbody>
              {keys.map((k) => {
                const p = props[k];
                const kinds = kindsOf(p);
                const cons = constraints(schema, p);
                return (
                  <tr key={k} id={'prop-' + k}>
                    <td>
                      <span className="mono">{k}</span>
                      {ident.includes(k) ? <span className="r-tag">identity {ident.indexOf(k) + 1}</span> : null}
                      {typeof p.description === 'string' ? <div className="r-sub">{p.description}</div> : null}
                    </td>
                    <td className="mono">{typeSummary(schema, p)}</td>
                    <td>{kinds.length === 2 ? 'both' : kinds[0] + ' only'}</td>
                    <td>{driftRule(k, p, props)}</td>
                    <td>{cons.length ? cons.map((c) => <div key={c} className="r-sub">{c}</div>) : <span className="muted">—</span>}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      </Card>
      {mine.length ? (
        <Card title="Relationship types" count={mine.length}>
          <div className="table-wrap">
            <table className="r-table">
              <thead>
                <tr>
                  <th scope="col">Relationship</th>
                  <th scope="col">From</th>
                  <th scope="col">To</th>
                  <th scope="col">Cardinality</th>
                  <th scope="col">Impact</th>
                </tr>
              </thead>
              <tbody>
                {mine.map((r) => (
                  <tr key={r.name}>
                    <td><span className="mono">{r.name}</span>{r.inverse_name ? <div className="r-sub">inverse: {r.inverse_name}</div> : null}</td>
                    <td>{(r.from_types || []).join(', ') || 'any'}</td>
                    <td>{(r.to_types || []).join(', ') || 'any'}</td>
                    <td>{(r.cardinality || '—').replace(/_/g, ' ')}</td>
                    <td>{r.impact?.mode && r.impact.mode !== 'none' ? r.impact.mode + ', ' + (r.impact.direction || '').replace(/_/g, ' ') : <span className="muted">none</span>}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      ) : null}
      <details className="r-raw">
        <summary>Raw JSON Schema</summary>
        <pre className="json">{JSON.stringify(schema, null, 2)}</pre>
      </details>
    </div>
  );
}
