// SPDX-License-Identifier: AGPL-3.0-only

// ImpactGraph draws an impact answer as columns by hops: the CIs taken
// down on the left, then what each hop reaches. Every affected CI has one
// "via" (the CI it was first reached from), so the answer is a tree and
// each node has one incoming line. Colours follow the badges: down is
// danger, degraded is warn; a CI already down by a reported failure is
// dashed. Selecting a node highlights its chain back to a start.
//
// CIs of the types in fold (those whose schema sets x-ngcdb-detail, such
// as a host's ports) are not drawn: each is counted on the nearest drawn
// CI it was reached through ("+2"), and what was reached through it hangs
// off that CI instead.
import { useMemo } from 'react';
import type { Affected, CI, ImpactResponse } from '../impact';

const NODE_W = 210;
const NODE_H = 46;
const COL_GAP = 70;
const ROW_GAP = 12;
const PAD = 8;

export interface GraphNode {
  ci: CI;
  start: boolean;
  affected?: Affected;
  parent?: string; // the nearest drawn CI it was reached through
  folded: Map<string, number>; // folded CIs reached through this one, by type
  x: number;
  y: number;
}

export function layout(res: ImpactResponse, fold: Set<string> = new Set()): { nodes: GraphNode[]; byId: Map<string, GraphNode>; width: number; height: number } {
  const byId = new Map<string, GraphNode>();
  const cols: GraphNode[][] = [res.start.map((ci) => ({ ci, start: true, folded: new Map(), x: 0, y: 0 }))];
  for (const n of cols[0]) byId.set(n.ci.id, n);

  // Each affected CI's drawn parent and column: a folded CI passes its own
  // parent on, so a chain through one keeps its order with no empty column.
  const affected = new Map(res.impacted.map((a) => [a.ci.id, a]));
  const drawnParent = new Map<string, string | undefined>();
  const parentOf = (id: string, seen = new Set<string>()): string | undefined => {
    if (byId.has(id) && !affected.has(id)) return id; // a start
    if (drawnParent.has(id)) return drawnParent.get(id);
    const a = affected.get(id);
    if (!a || seen.has(id)) return undefined;
    seen.add(id);
    const up = a.via.ci;
    const p = !affected.has(up) || !fold.has(affected.get(up)!.ci.type) ? up : parentOf(up, seen);
    drawnParent.set(id, p);
    return p;
  };
  const colOf = new Map<string, number>(res.start.map((c) => [c.id, 0]));
  const column = (id: string): number => {
    if (colOf.has(id)) return colOf.get(id)!;
    const p = parentOf(id);
    const c = p === undefined ? 1 : column(p) + 1;
    colOf.set(id, c);
    return c;
  };

  const byDepth = new Map<number, Affected[]>();
  const pendingFold: Affected[] = [];
  for (const a of res.impacted) {
    if (byId.has(a.ci.id)) continue; // a start reached again
    if (fold.has(a.ci.type)) { pendingFold.push(a); continue; }
    const d = column(a.ci.id);
    const list = byDepth.get(d) || [];
    list.push(a);
    byDepth.set(d, list);
  }
  const depths = [...byDepth.keys()].sort((a, b) => a - b);
  for (const d of depths) {
    const prev = cols[cols.length - 1];
    const order = new Map(prev.map((n, i) => [n.ci.id, i]));
    // Keep children next to their parent's row so lines rarely cross;
    // within a parent, down before degraded, then by name.
    const list = byDepth.get(d)!.slice().sort((a, b) =>
      (order.get(parentOf(a.ci.id) ?? '') ?? 1e9) - (order.get(parentOf(b.ci.id) ?? '') ?? 1e9)
      || (a.impact === b.impact ? 0 : a.impact === 'full' ? -1 : 1)
      || a.ci.name.localeCompare(b.ci.name));
    const col = list.map((a): GraphNode => ({ ci: a.ci, start: false, affected: a, parent: parentOf(a.ci.id), folded: new Map(), x: 0, y: 0 }));
    for (const n of col) byId.set(n.ci.id, n);
    cols.push(col);
  }
  for (const a of pendingFold) {
    const p = byId.get(parentOf(a.ci.id) ?? '');
    if (p) p.folded.set(a.ci.type, (p.folded.get(a.ci.type) || 0) + 1);
  }
  const rows = Math.max(...cols.map((c) => c.length));
  const height = PAD * 2 + rows * NODE_H + (rows - 1) * ROW_GAP;
  cols.forEach((col, i) => {
    // Centre short columns against the tallest.
    const colH = col.length * NODE_H + (col.length - 1) * ROW_GAP;
    const top = PAD + (height - PAD * 2 - colH) / 2;
    col.forEach((n, j) => {
      n.x = PAD + i * (NODE_W + COL_GAP);
      n.y = top + j * (NODE_H + ROW_GAP);
    });
  });
  const width = PAD * 2 + cols.length * NODE_W + (cols.length - 1) * COL_GAP;
  return { nodes: cols.flat(), byId, width, height };
}

// chainOf is the node's ID and those of every CI back to a start.
export function chainOf(byId: Map<string, GraphNode>, id: string): Set<string> {
  const out = new Set<string>();
  let n = byId.get(id);
  while (n && !out.has(n.ci.id)) {
    out.add(n.ci.id);
    n = n.parent ? byId.get(n.parent) : undefined;
  }
  return out;
}

function clip(s: string, n: number): string {
  return s.length > n ? s.slice(0, n - 1) + '…' : s;
}

function subline(n: GraphNode): string {
  if (n.start) return n.ci.type + ' · taken down';
  const a = n.affected!;
  const g = a.groups?.find((x) => x.members > 1);
  if (g) return `${n.ci.type} · ${g.members - g.down} of ${g.members} left`;
  return `${n.ci.type} · via ${a.via.relationship}`;
}

function tone(n: GraphNode): string {
  if (n.start) return 'start';
  return n.affected!.impact === 'full' ? 'down' : 'degraded';
}

function foldedCount(n: GraphNode): number {
  let k = 0;
  for (const v of n.folded.values()) k += v;
  return k;
}

export function ImpactGraph({ res, fold, typeLabel, selected, onSelect }: {
  res: ImpactResponse;
  fold: Set<string>;
  typeLabel(type: string): string;
  selected: string;
  onSelect(id: string): void;
}) {
  const { nodes, byId, width, height } = useMemo(() => layout(res, fold), [res, fold]);
  const chain = useMemo(() => (selected ? chainOf(byId, selected) : new Set<string>()), [byId, selected]);

  return (
    <div className="whatif-graph-wrap">
      <svg
        className="whatif-graph"
        width={width}
        height={height}
        viewBox={`0 0 ${width} ${height}`}
        role="group"
        aria-label="Impact graph: the CIs taken down on the left, then what each hop reaches"
      >
        {nodes.filter((n) => n.parent && byId.has(n.parent)).map((n) => {
          const p = byId.get(n.parent!)!;
          const x1 = p.x + NODE_W;
          const y1 = p.y + NODE_H / 2;
          const x2 = n.x;
          const y2 = n.y + NODE_H / 2;
          const mid = (x1 + x2) / 2;
          const on = chain.has(n.ci.id) && chain.has(p.ci.id);
          return (
            <path
              key={'e' + n.ci.id}
              className={'whatif-edge edge-' + tone(n) + (on ? ' is-chain' : '')}
              d={`M${x1},${y1} C${mid},${y1} ${mid},${y2} ${x2},${y2}`}
            />
          );
        })}
        {nodes.map((n) => {
          const sel = n.ci.id === selected;
          const cls = ['whatif-node', 'node-' + tone(n)];
          if (n.affected?.already_down) cls.push('is-already');
          if (sel) cls.push('is-sel');
          else if (chain.has(n.ci.id)) cls.push('is-chain');
          return (
            <g
              key={n.ci.id}
              className={cls.join(' ')}
              transform={`translate(${n.x},${n.y})`}
              tabIndex={0}
              role="button"
              aria-pressed={sel}
              aria-label={`${n.ci.name}, ${subline(n)}${n.start ? '' : ', ' + (n.affected!.impact === 'full' ? 'down' : 'degraded')}${[...n.folded].map(([t, k]) => `, and ${k} ${typeLabel(t)} not drawn`).join('')}`}
              onClick={() => onSelect(sel ? '' : n.ci.id)}
              onKeyDown={(e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); onSelect(sel ? '' : n.ci.id); } }}
            >
              <title>{`${n.ci.name} (${n.ci.type})${n.ci.owner ? ' · ' + n.ci.owner : ''}`
                + [...n.folded].map(([t, k]) => `
+ ${k} ${typeLabel(t)} (not drawn)`).join('')}</title>
              <rect width={NODE_W} height={NODE_H} />
              <rect className="whatif-bar" width={4} height={NODE_H} />
              <text x={12} y={19} className="whatif-name">{clip(n.ci.name, foldedCount(n) ? 19 : 24)}</text>
              {foldedCount(n) ? <text x={NODE_W - 8} y={19} textAnchor="end" className="whatif-folded">+{foldedCount(n)}</text> : null}
              <text x={12} y={36} className="whatif-sub">{clip(subline(n), 30)}</text>
            </g>
          );
        })}
      </svg>
    </div>
  );
}
