// SPDX-License-Identifier: AGPL-3.0-only

// History is a context's change_log rows, newest first: one collapsed row
// per change (time, operation, the fields it touched, the source),
// expanding to the actor and the diff, as the CI page's Changes tab.
import { useState } from 'react';
import { Time, actorText, scalarText } from '../format';
import type { Change } from '../ci/model';
import { Card, ErrorBox } from '../ui/parts';

const OP: Record<string, string> = { create: 'Created', update: 'Changed', delete: 'Deleted' };
const FOLD = 25; // rows shown before "Show all"

const show = (v: unknown) => (v !== null && typeof v === 'object' ? JSON.stringify(v) : scalarText(v));
const field = (f: string) => f.replace(/_/g, ' ');

export function History({ history, error, limit }: { history: Change[] | null; error: unknown; limit: number }) {
  const [open, setOpen] = useState<Set<number>>(new Set());
  const [all, setAll] = useState(false);
  if (error) return <Card title="History"><ErrorBox error={error} /></Card>;
  if (!history) return <Card title="History"><p className="muted">Loading history…</p></Card>;
  const entries = [...history].sort((a, b) => b.id - a.id);
  const shown = all ? entries : entries.slice(0, FOLD);
  const toggle = (id: number) => {
    const n = new Set(open);
    if (n.has(id)) n.delete(id); else n.add(id);
    setOpen(n);
  };
  const what = (c: Change) => {
    const fields = c.diff.map((d) => field(d.field));
    if (c.op !== 'update') return '';
    return fields.slice(0, 4).join(', ') + (fields.length > 4 ? ' and ' + (fields.length - 4) + ' more' : '');
  };
  return (
    <Card title="History" count={entries.length}>
      {entries.length === 0 ? <p className="r-empty">No changes recorded.</p> : (
        <ol className="r-timeline">
          {shown.map((c) => (
            <li key={c.id}>
              <button type="button" className="r-tl-row" aria-expanded={open.has(c.id)} onClick={() => toggle(c.id)}>
                <span className="r-tl-time"><Time iso={c.at} rel /></span>
                <span className="r-tl-op">{OP[c.op] || c.op}</span>
                <span className="r-tl-what">{what(c)}</span>
                <span className="r-tl-who">{c.source}</span>
              </button>
              {open.has(c.id) ? (
                <div className="r-tl-body">
                  <p className="r-quiet">By {actorText(c.actor)} through {c.source}, <Time iso={c.at} />.</p>
                  <table className="r-diff-table">
                    <tbody>
                      {c.diff.map((d, i) => (
                        <tr key={i}>
                          <th scope="row">{field(d.field)}</th>
                          <td>{d.old !== undefined ? <span className="diff-old mono">{show(d.old)}</span> : null}</td>
                          <td>{d.new !== undefined ? <span className="diff-new mono">{show(d.new)}</span> : null}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              ) : null}
            </li>
          ))}
        </ol>
      )}
      {entries.length > shown.length ? <button type="button" className="link-btn" onClick={() => setAll(true)}>Show all {entries.length}</button> : null}
      {entries.length >= limit ? <p className="r-quiet">The latest {limit} changes.</p> : null}
    </Card>
  );
}
