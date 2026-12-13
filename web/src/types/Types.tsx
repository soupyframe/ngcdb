// SPDX-License-Identifier: AGPL-3.0-only

// The CI types page (#/types): every type, and the server's schema files
// waiting to be applied. Types are YAML in Git; the page only lists them
// and applies the files the server was started with (NGCDB_SCHEMA_DIR).
import { useEffect, useState } from 'react';
import type { Host } from '../host';
import { Time } from '../format';
import { propsOf, typeLabel, type CIType } from '../schema';
import { Card, Empty, ErrorBox, Head } from '../ui/parts';

interface DiffLine { op: ' ' | '+' | '-'; text: string }
interface Change { kind: 'ci_type' | 'relationship_type'; name: string; status: 'new' | 'changed' | 'unchanged' | 'not_in_files'; server_version?: number; diff: DiffLine[] }
interface Pending { dir: string; changes: Change[] }

export function Types({ host }: { host: Host }) {
  const [types, setTypes] = useState<CIType[] | null>(null);
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    document.title = 'Types · ngcdb';
    host.api<CIType[]>('/types')
      .then((t) => setTypes([...t].sort((a, b) => typeLabel(a).localeCompare(typeLabel(b)))))
      .catch(setError);
    (document.querySelector('.react-page h1') as HTMLElement | null)?.focus();
  }, [host]);

  if (error) return <ErrorBox error={error} />;
  if (!types) return <p className="muted">Loading types…</p>;
  return (
    <div className="r-page">
      <Head title="CI types" sub={types.length + ' types, defined in YAML files and applied with ngcdbctl schema apply or from the schema files below.'} />
      <SchemaFiles host={host} />
      {types.length === 0 ? (
        <Empty>No types yet. Apply a schema pack: <code>ngcdbctl schema apply schema-packs/infra</code></Empty>
      ) : (
        <Card>
          <div className="table-wrap">
            <table className="r-table">
              <thead>
                <tr>
                  <th scope="col">Type</th>
                  <th scope="col">Description</th>
                  <th scope="col" className="num">Attributes</th>
                  <th scope="col">Identity</th>
                  <th scope="col">Updated</th>
                </tr>
              </thead>
              <tbody>
                {types.map((t) => (
                  <tr key={t.name}>
                    <td>
                      <a href={'#/types/' + encodeURIComponent(t.name)}>{typeLabel(t)}</a>
                      {t.display_name ? <div className="r-sub mono">{t.name}</div> : null}
                    </td>
                    <td>{t.description || <span className="muted">—</span>}</td>
                    <td className="num">{Object.keys(propsOf(t)).length}</td>
                    <td>{(t.identity_keys || []).join(', ') || <span className="muted">—</span>}</td>
                    <td><Time iso={t.updated_at} rel /></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      )}
    </div>
  );
}

// hunks keeps changed lines with two lines of context; longer unchanged
// runs become null ("⋯"), as in diff -u.
function hunks(lines: DiffLine[]): (DiffLine | null)[] {
  const keep = lines.map((l, i) => l.op !== ' ' || lines.slice(Math.max(0, i - 2), i + 3).some((m) => m.op !== ' '));
  const out: (DiffLine | null)[] = [];
  lines.forEach((l, i) => {
    if (keep[i]) out.push(l);
    else if (i === 0 || keep[i - 1]) out.push(null);
  });
  return out;
}

const KIND_LABEL = { ci_type: 'CI type', relationship_type: 'relationship type' };

function SchemaFiles({ host }: { host: Host }) {
  const [p, setP] = useState<Pending | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [absent, setAbsent] = useState(false);
  const [busy, setBusy] = useState(false);
  const [applyError, setApplyError] = useState<unknown>(null);

  const load = () => {
    setError(null);
    host.api<Pending>('/schema/pending').then(setP).catch((e: { status?: number }) => {
      if (e?.status === 404) setAbsent(true);
      else setError(e);
    });
  };
  useEffect(load, [host]);

  if (absent) return null;
  if (error) return <Card title="Schema files"><ErrorBox error={error} /><button type="button" className="btn" onClick={load}>Check again</button></Card>;
  if (!p) return null;
  const pending = p.changes.filter((c) => c.status === 'new' || c.status === 'changed');
  const serverOnly = p.changes.filter((c) => c.status === 'not_in_files');

  const apply = async () => {
    setBusy(true);
    setApplyError(null);
    try {
      const res = await host.api<{ results: { name: string; result: string }[] }>('/schema/apply', { method: 'POST' });
      const done = res.results.filter((r) => r.result === 'created' || r.result === 'updated').map((r) => r.result + ' ' + r.name);
      host.changed();
      host.go('#/types', done.length ? 'Applied the schema files: ' + done.join(', ') + '.' : 'The server already matched the files.');
    } catch (e) {
      setApplyError(e);
      setBusy(false);
    }
  };

  // Up to date: one quiet line, not a card (guide §1.2).
  if (!pending.length) {
    return (
      <p className="r-quiet">
        Schema files in <code>{p.dir}</code> match the server.{' '}
        <button type="button" className="link-btn" onClick={load}>Check again</button>
      </p>
    );
  }
  return (
    <Card
      title="Schema files waiting"
      count={pending.length}
      actions={<span className="r-sub">from <code>{p.dir}</code> on the server</span>}
    >
      <ul className="r-list">
        {pending.map((c) => (
          <li key={c.kind + c.name}>
            <div className="r-row">
              <span className={'r-tag ' + (c.status === 'new' ? 'r-tag-new' : 'r-tag-changed')}>{c.status}</span>
              {c.kind === 'ci_type' && c.status === 'changed'
                ? <a href={'#/types/' + encodeURIComponent(c.name)}>{c.name}</a>
                : <span>{c.name}</span>}
              <span className="r-sub">{KIND_LABEL[c.kind]}{c.server_version ? ', now version ' + c.server_version : ''}</span>
            </div>
            <details className="r-diff" open={c.status === 'changed'}>
              <summary>{c.status === 'new' ? 'Show definition' : 'Changes'}</summary>
              <pre className="json">
                {hunks(c.diff).map((l, i) => (l === null
                  ? <span key={i} className="muted">{'  ⋯\n'}</span>
                  : <span key={i} className={l.op === '+' ? 'diff-new' : l.op === '-' ? 'diff-old' : 'muted'}>{l.op + ' ' + l.text + '\n'}</span>))}
              </pre>
            </details>
          </li>
        ))}
      </ul>
      {serverOnly.length ? <p className="r-sub">On the server but not in the files (left as they are): {serverOnly.map((c) => c.name).join(', ')}</p> : null}
      {applyError ? <ErrorBox error={applyError} /> : null}
      <div className="r-actions">
        <button type="button" className="btn btn-primary" disabled={busy} onClick={apply}>
          {busy ? 'Applying…' : 'Apply ' + pending.length + (pending.length === 1 ? ' change' : ' changes')}
        </button>
        <button type="button" className="btn" onClick={load}>Check for updates</button>
      </div>
    </Card>
  );
}
