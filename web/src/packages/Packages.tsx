// SPDX-License-Identifier: AGPL-3.0-only

// The packages page (#/packages?name=&match=exact&op=lt&version=&type=&q=&sel=):
// which CIs have this package, at which versions? It asks GET
// /api/packages for a name (exact or a prefix), optionally at, below or
// above a version (compared the way rpm and dpkg order them), and lists
// the installs with a preview of the selected CI. Retired CIs are left
// out by the server.
import { useEffect, useMemo, useState, type FormEvent } from 'react';
import { Explorer, type Column } from '../Explorer';
import { Time, plural } from '../format';
import { replaceParams, type Host } from '../host';
import { typeLabel, type CIType } from '../schema';
import { ErrorBox, Head, StatusBadge } from '../ui/parts';
import type { CI } from '../ci/model';
import { CIPreview } from '../cis/Preview';

const LIMIT = 1000; // the API's default page

const VERSION_OPS: [string, string][] = [['', 'any version'], ['eq', '='], ['lt', '<'], ['le', '≤'], ['gt', '>'], ['ge', '≥']];
const VERSION_PARAM: Record<string, string> = { eq: 'version', lt: 'version_lt', le: 'version_le', gt: 'version_gt', ge: 'version_ge' };

interface Install {
  ci: { id: string; type: string; name: string; status: string };
  package: { name: string; version: string; arch?: string; repo?: string };
  source: string;
  first_seen: string;
}

interface Loaded {
  types: CIType[];
  names: Map<string, CI>;
  installs: Install[] | null;
  error: unknown;
}

const keyOf = (i: Install) => [i.ci.id, i.package.name, i.package.version, i.package.arch || '', i.source].join('|');

export function Packages({ host }: { host: Host }) {
  const q = host.query;
  const name = (q.get('name') || '').trim();
  const exact = q.get('match') === 'exact';
  const op = VERSION_PARAM[q.get('op') || ''] ? q.get('op')! : '';
  const version = (q.get('version') || '').trim();
  const typeName = q.get('type') || '';

  const [form, setForm] = useState({ name, match: exact ? 'exact' : '', op, version, type: typeName });
  const [data, setData] = useState<Loaded | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [text, setText] = useState(() => q.get('q') || '');
  const [needle, setNeedle] = useState(text.trim().toLowerCase());

  useEffect(() => {
    document.title = (name ? name + ' · ' : '') + 'Packages · ngcdb';
    let live = true;
    (async () => {
      const types = await host.api<CIType[]>('/types');
      types.sort((a, b) => typeLabel(a).localeCompare(typeLabel(b)));
      if (!name) return { types, names: new Map(), installs: null, error: null };
      const params = new URLSearchParams();
      params.set(exact ? 'name' : 'name_prefix', name);
      if (op && version) params.set(VERSION_PARAM[op], version);
      if (typeName) params.set('type', typeName);
      const [installs, all] = await Promise.all([
        host.api<Install[]>('/packages?' + params).then((x) => ({ x, e: null as unknown }), (e) => ({ x: null, e })),
        host.cis<CI>().catch(() => ({ cis: [] as CI[] })),
      ]);
      return { types, names: new Map(all.cis.map((c) => [c.id, c])), installs: installs.x, error: installs.e };
    })().then((d) => { if (live) setData(d); }, (e) => { if (live) setError(e); });
    return () => { live = false; };
  }, [host, name, exact, op, version, typeName]);

  useEffect(() => {
    if (data) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
    if (data && !name) document.getElementById('pkg-name')?.focus();
  }, [data, name]);
  useEffect(() => {
    const t = setTimeout(() => {
      setNeedle(text.trim().toLowerCase());
      replaceParams({ q: text.trim() });
    }, 120);
    return () => clearTimeout(t);
  }, [text]);

  const installs = data?.installs;
  const shown = useMemo(() => {
    const list = installs || [];
    if (!needle) return list;
    return list.filter((i) => [i.ci.name, i.ci.type, i.package.name, i.package.version, i.package.arch, i.package.repo, i.source]
      .join('\n').toLowerCase().includes(needle));
  }, [installs, needle]);
  const typeByName = useMemo(() => new Map((data?.types || []).map((t) => [t.name, t])), [data]);
  const columns = useMemo(() => installColumns(installs || [], typeByName), [installs, typeByName]);

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    const p = new URLSearchParams();
    if (form.name.trim()) p.set('name', form.name.trim());
    if (form.match) p.set('match', form.match);
    if (form.op && form.version.trim()) { p.set('op', form.op); p.set('version', form.version.trim()); }
    if (form.type) p.set('type', form.type);
    location.hash = '#/packages' + (p.toString() ? '?' + p : '');
  };

  if (error) return <ErrorBox error={error} />;
  if (!data) return <p className="loading" role="status">Loading packages…</p>;

  const set = (k: keyof typeof form) => (v: string) => setForm((f) => ({ ...f, [k]: v }));
  return (
    <div className="r-page r-cis">
      <Head title="Packages" sub="Which CIs have a package installed, as collectors report it" />
      <form className="filters" role="search" onSubmit={submit}>
        <div className="field">
          <label htmlFor="pkg-match">Name</label>
          <select id="pkg-match" value={form.match} onChange={(e) => set('match')(e.target.value)}>
            <option value="">starts with</option>
            <option value="exact">is exactly</option>
          </select>
        </div>
        <div className="field grow">
          <label htmlFor="pkg-name">Package</label>
          <input id="pkg-name" type="search" placeholder="openssl" autoComplete="off" spellCheck={false}
            value={form.name} onChange={(e) => set('name')(e.target.value)} />
        </div>
        <div className="field">
          <label htmlFor="pkg-op">Version</label>
          <select id="pkg-op" value={form.op} onChange={(e) => set('op')(e.target.value)}>
            {VERSION_OPS.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
          </select>
        </div>
        <div className="field">
          <label htmlFor="pkg-version" title="Compared the way rpm and dpkg order versions">Compared with</label>
          <input id="pkg-version" type="text" placeholder="3.0.14" autoComplete="off" spellCheck={false} className="mono"
            value={form.version} disabled={!form.op} onChange={(e) => set('version')(e.target.value)} />
        </div>
        <div className="field">
          <label htmlFor="pkg-type">CI type</label>
          <select id="pkg-type" value={form.type} onChange={(e) => set('type')(e.target.value)}>
            <option value="">All types</option>
            {data.types.map((t) => <option key={t.name} value={t.name}>{typeLabel(t)}</option>)}
          </select>
        </div>
        <button type="submit" className="btn btn-primary">Search</button>
      </form>
      {!name ? (
        <p className="r-quiet">Enter a package name, for example <code>openssl</code>. A CI's own packages are on its page, under More.</p>
      ) : data.error ? (
        <ErrorBox error={data.error} />
      ) : (
        <Results host={host} installs={installs!} shown={shown} needle={needle} text={text} setText={setText}
          columns={columns} data={data} typeByName={typeByName} />
      )}
    </div>
  );
}

function Results({ host, installs, shown, needle, text, setText, columns, data, typeByName }: {
  host: Host;
  installs: Install[];
  shown: Install[];
  needle: string;
  text: string;
  setText(s: string): void;
  columns: Column<Install>[];
  data: Loaded;
  typeByName: Map<string, CIType>;
}) {
  if (!installs.length) return <p className="r-empty">No CI has a matching package. Collectors (ngcdb-agent, Ansible facts) report them.</p>;
  const cis = new Set(installs.map((i) => i.ci.id)).size;
  const versions = new Set(installs.map((i) => i.package.name + ' ' + i.package.version)).size;
  const pkgNames = [...new Set(installs.map((i) => i.package.name))];
  const more = installs.length >= LIMIT ? ` (the first ${LIMIT}; narrow the search to see the rest)` : '';
  const count = needle ? `${shown.length} of ${installs.length} installs match` : '';
  return (
    <>
      <p className="r-summary">
        {pkgNames.length === 1 ? <><span className="mono">{pkgNames[0]}</span> on </> : <>{pkgNames.length} packages on </>}
        <strong>{cis}</strong> {plural(cis, 'CI', 'CIs')} · <strong>{versions}</strong> {plural(versions, 'version', 'versions')}
        {' '}· {installs.length} {plural(installs.length, 'install', 'installs')}{more}
      </p>
      {installs.length > 10 ? (
        <div className="filters">
          <div className="field grow">
            <label htmlFor="pkg-q">Filter</label>
            <input id="pkg-q" type="search" placeholder="Filter these installs" autoComplete="off" value={text}
              aria-describedby="list-count" onChange={(e) => setText(e.target.value)} />
          </div>
        </div>
      ) : null}
      {count ? <p className="muted" role="status" id="list-count">{count}</p> : null}
      <Explorer
        host={host}
        caption="Package installs"
        rows={shown}
        columns={columns}
        rowKey={keyOf}
        href={(i) => '#/cis/' + i.ci.id + '?at=packages'}
        selected={host.query.get('sel') || ''}
        preview={(i) => {
          const ci = data.names.get(i.ci.id);
          if (!ci) {
            return (
              <div className="r-pv">
                <h2 className="r-pv-name">{i.ci.name}</h2>
                <div className="r-pv-actions"><a className="btn btn-primary btn-small" href={'#/cis/' + i.ci.id}>Open</a></div>
              </div>
            );
          }
          return (
            <CIPreview key={ci.id} ci={ci} type={typeByName.get(ci.type)} />
          );
        }}
      />
    </>
  );
}

// installColumns: the CI (a link, its type under it), status when a listed
// CI isn't active, the package, its version (and arch), the source when
// more than one reports, and when it was first seen; six at most (guide §5).
function installColumns(rows: Install[], typeByName: Map<string, CIType>): Column<Install>[] {
  const cols: Column<Install>[] = [
    {
      label: 'CI',
      cell: (i) => <><a href={'#/cis/' + i.ci.id}>{i.ci.name}</a><div className="sub">{typeLabel(typeByName.get(i.ci.type), i.ci.type)}</div></>,
    },
  ];
  if (rows.some((i) => i.ci.status !== 'active')) {
    cols.push({ label: 'Status', className: 'r-col-status', cell: (i) => <StatusBadge status={i.ci.status} /> });
  }
  if (new Set(rows.map((i) => i.package.name)).size > 1) cols.push({ label: 'Package', cell: (i) => i.package.name });
  cols.push({
    label: 'Version',
    cell: (i) => <><span className="mono">{i.package.version}</span>{i.package.arch ? <span className="r-sub"> {i.package.arch}</span> : null}</>,
  });
  if (new Set(rows.map((i) => i.source)).size > 1) cols.push({ label: 'Source', cell: (i) => i.source });
  cols.push({ label: 'First seen', cell: (i) => <Time iso={i.first_seen} rel /> });
  return cols;
}
