// SPDX-License-Identifier: AGPL-3.0-only

// Explorer is a list page's layout: a table on the left and
// a preview pane showing the selected row. j/k (or the arrows) move the
// selection and Enter opens the row's own page, through the shell's key
// handler (Host.setActiveList). Under 900px nothing is selected at first,
// and a selected row's preview covers the list until it is closed.
import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { replaceParams, type Host } from './host';

const EXPLORER_ROWS = 500; // rows drawn before "Show all"

export interface Column<R> {
  // id names a sortable column (with onSort); label is its heading.
  id?: string;
  label: string;
  cell(row: R): ReactNode;
  num?: boolean;
  // className goes on the column's cells and heading (a narrow status column).
  className?: string;
}

function cellClass<R>(c: Column<R>): string | undefined {
  return [c.num ? 'num' : '', c.className || ''].filter(Boolean).join(' ') || undefined;
}

interface Props<R> {
  host: Host;
  caption: string;
  rows: R[];
  columns: Column<R>[];
  rowKey(row: R): string;
  href?(row: R): string; // '' for a row with no page of its own
  preview(row: R): ReactNode;
  selected?: string;
  // sort is the sorted column's id, '-id' descending; onSort makes the
  // headings of columns with an id buttons that ask for a sort.
  sort?: string;
  onSort?(id: string): void;
  // selection turns on a checkbox column: the keys ticked, a change to
  // them (onSelect with the keys and whether they are now ticked), and the
  // name a row's checkbox is read out with.
  selection?: Set<string>;
  onSelect?(keys: string[], on: boolean): void;
  rowLabel?(row: R): string;
  // reading gives the preview most of the width and the list the rest:
  // for rows whose details are long text (known errors), not fields.
  reading?: boolean;
}

function useMedia(query: string): boolean {
  const mql = useMemo(() => window.matchMedia(query), [query]);
  const [on, setOn] = useState(mql.matches);
  useEffect(() => {
    const f = () => setOn(mql.matches);
    mql.addEventListener('change', f);
    return () => mql.removeEventListener('change', f);
  }, [mql]);
  return on;
}

export function Explorer<R>({ host, caption, rows, columns, rowKey, href, preview, selected, sort, onSort, selection, onSelect, rowLabel, reading }: Props<R>) {
  const narrow = useMedia('(max-width: 900px)');
  const [limit, setLimit] = useState(EXPLORER_ROWS);
  const [sel, setSel] = useState(selected || '');
  // picked is true once the person chose a row (or closed one): only then
  // does the URL change, and under 900px the preview cover the list.
  const [picked, setPicked] = useState(false);
  const el = useRef<HTMLDivElement>(null);
  const pane = useRef<HTMLElement>(null);
  const tbody = useRef<HTMLTableSectionElement>(null);

  const shown = rows.slice(0, limit);
  // The selected row, else (on a wide screen, before a choice) the first.
  const current = shown.find((r) => rowKey(r) === sel) ?? (narrow || picked ? undefined : shown[0]);
  const currentKey = current ? rowKey(current) : '';

  const choose = (row: R | undefined) => {
    const k = row ? rowKey(row) : '';
    setSel(k);
    setPicked(true);
    replaceParams({ sel: k });
  };

  // The shell's key handler calls move and open; keep them on a ref so the
  // registration doesn't change on every render.
  const keys = useRef({ move: (_d: number) => {}, open: () => {} });
  keys.current.move = (d: number) => {
    if (!shown.length) return;
    const i = shown.findIndex((r) => rowKey(r) === currentKey);
    choose(shown[Math.max(0, Math.min(shown.length - 1, i < 0 ? 0 : i + d))]);
  };
  keys.current.open = () => {
    const to = current && href ? href(current) : '';
    if (to) location.hash = to;
  };
  useEffect(() => {
    if (!el.current) return;
    host.setActiveList({ el: el.current, move: (d) => keys.current.move(d), open: () => keys.current.open() });
    return () => host.setActiveList(null);
  }, [host]);

  // Keep the selected row in view and the pane scrolled to its top.
  useEffect(() => {
    tbody.current?.querySelector('tr.is-sel')?.scrollIntoView({ block: 'nearest' });
    if (pane.current) pane.current.scrollTop = 0;
  }, [currentKey]);

  return (
    <div ref={el} className={'explorer' + (reading ? ' explorer-reading' : '') + (picked && current ? ' has-sel' : '')}>
      <div className="list-pane card">
        <div className="table-wrap">
          <table className="stack rows">
            <caption className="visually-hidden">{caption}</caption>
            <thead>
              <tr>{selection && onSelect ? (
                <th scope="col" className="r-col-check">
                  <input type="checkbox" aria-label={'Select all ' + rows.length}
                    checked={rows.length > 0 && rows.every((r) => selection.has(rowKey(r)))}
                    ref={(el) => { if (el) el.indeterminate = rows.some((r) => selection.has(rowKey(r))) && !rows.every((r) => selection.has(rowKey(r))); }}
                    onChange={(e) => onSelect(rows.map(rowKey), e.target.checked)} />
                </th>
              ) : null}{columns.map((c) => {
                if (!onSort || !c.id) return <th key={c.label} scope="col" className={cellClass(c)}>{c.label}</th>;
                const dir = sort === c.id ? 'ascending' : sort === '-' + c.id ? 'descending' : undefined;
                return (
                  <th key={c.label} scope="col" className={cellClass(c)} aria-sort={dir}>
                    <button type="button" className="th-sort" onClick={() => onSort(c.id!)}>
                      {c.label}<span className="th-sort-mark" aria-hidden="true">{dir === 'ascending' ? ' ▲' : dir === 'descending' ? ' ▼' : ''}</span>
                    </button>
                  </th>
                );
              })}</tr>
            </thead>
            <tbody ref={tbody}>
              {shown.map((row) => {
                const k = rowKey(row);
                const on = k === currentKey;
                return (
                  <tr
                    key={k}
                    className={on ? 'is-sel' : undefined}
                    aria-current={on ? 'true' : undefined}
                    onClick={(ev) => { if (!(ev.target as Element).closest('a, button, input, label, summary')) choose(row); }}
                    onDoubleClick={(ev) => { const to = href?.(row); if (to && !(ev.target as Element).closest('a, button')) location.hash = to; }}
                  >
                    {selection && onSelect ? (
                      <td className="r-col-check">
                        <input type="checkbox" aria-label={'Select ' + (rowLabel ? rowLabel(row) : k)} checked={selection.has(k)}
                          onChange={(e) => onSelect([k], e.target.checked)} />
                      </td>
                    ) : null}
                    {columns.map((c) => <td key={c.label} data-label={c.label} className={cellClass(c)}>{c.cell(row)}</td>)}
                  </tr>
                );
              })}
              {rows.length === 0 ? <tr><td colSpan={columns.length + (selection ? 1 : 0)} className="muted">Nothing to show.</td></tr> : null}
            </tbody>
          </table>
        </div>
        {rows.length > limit ? (
          <button type="button" className="btn show-all" onClick={() => setLimit(Infinity)}>Show all {rows.length}</button>
        ) : null}
      </div>
      <aside ref={pane} className="preview card" aria-label="Details of the selected row">
        {current ? (
          <>
            <button type="button" className="btn btn-small preview-close" onClick={() => choose(undefined)}>Back to the list</button>
            {preview(current)}
          </>
        ) : (
          <p className="muted">Select a row to see its details here.</p>
        )}
      </aside>
    </div>
  );
}
