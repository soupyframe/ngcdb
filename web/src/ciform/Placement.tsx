// SPDX-License-Identifier: AGPL-3.0-only

// Placement is the "Runs on" section of a new CI whose type sets
// x-ngcdb-placed-via: pick a CI the relationship allows, and its observed
// services (ngcdb-agent's list) are offered. Picking one or more fills the
// name (the first one's display name), the first name key other than name
// (x-ngcdb-name-keys, such as processes) with their processes, the field
// named like the host's list (services) with their names, every field
// named like one of the services' other keys (listen_ports as a union,
// product when they agree) and the host's environment. Typed values stay;
// what the picks filled follows them. Nothing here knows a CI type.
import { useEffect, useState, type Dispatch, type SetStateAction } from 'react';
import type { Host } from '../host';
import { scalarText } from '../format';
import type { RelType, Schema } from '../schema';
import type { CI } from '../ci/model';
import { words } from '../ci/model';
import { deepEqual, draftOf, read, type Spec } from './fields';
import { effectiveOf, fillEmpty, type FormState } from './state';

export interface PlacementPick { rel: string; hostId: string; hostName: string }

export interface Service {
  name: string;
  display_name?: string;
  process?: string;
  state?: string;
  package?: string;
  version?: string;
  listen_ports?: number[];
  [k: string]: unknown;
}

// Keys of a service that describe the service itself, never a CI field.
const SERVICE_ONLY = ['name', 'display_name', 'process', 'state', 'start', 'package', 'version', 'file_version'];
// The host attribute that holds its services; a CI field of the same name
// takes the picked ones' names.
const SERVICES = 'services';
const CI_LIMIT = 5000;

function servicesOf(c: CI): Service[] | null {
  const st = (c.attributes || {})[SERVICES];
  const v = st?.observed?.value;
  return Array.isArray(v) ? (v as Service[]) : null;
}

// fillAuto sets a field that is empty or still holds what the picks put
// there last; undefined clears what they had filled.
function fillAuto(f: FormState, specs: Map<string, Spec>, k: string, v: unknown): FormState {
  const spec = specs.get(k);
  if (!spec) return f;
  let cur: unknown;
  try { cur = read(spec, f.drafts[k]); } catch { return f; }
  if (cur !== undefined && !(k in f.auto && deepEqual(cur, f.auto[k]))) return f;
  const auto = { ...f.auto };
  if (v === undefined) delete auto[k]; else auto[k] = v;
  return { ...f, auto, drafts: { ...f.drafts, [k]: draftOf(spec, v) } };
}

// applyPicks fills the form from the picked services of a host. Several
// services may make one component (a product's management services): the
// name comes from the first; lists are the union; any other key only when
// every picked service agrees on it. env is the host's environment.
// A proposal (several hosts) passes the same service from each.
export function applyPicks(f0: FormState, specs: Map<string, Spec>, nameKey: string | undefined, list: Service[], env: unknown): FormState {
  let f = f0;
  const label = list.length ? list[0].display_name || list[0].name : '';
  if (!f.name.trim() || f.name === f.autoName) f = { ...f, name: label, autoName: label };
  if (nameKey) {
    const procs = [...new Set(list.map((x) => x.process).filter((p): p is string => !!p))];
    f = fillAuto(f, specs, nameKey, procs.length ? procs : undefined);
  }
  if (nameKey !== SERVICES) f = fillAuto(f, specs, SERVICES, list.length ? [...new Set(list.map((x) => x.name))] : undefined);
  f = fillEmpty(f, specs, 'environment', env);
  const keys = new Set([...Object.keys(f.auto), ...list.flatMap((x) => Object.keys(x))]);
  for (const k of keys) {
    if (SERVICE_ONLY.includes(k) || k === nameKey || k === SERVICES || k === 'environment') continue;
    const vals = list.map((x) => x[k]).filter((v) => v !== undefined && v !== null);
    let v: unknown;
    if (vals.length && vals.every(Array.isArray)) {
      v = [...new Set((vals as unknown[][]).flat())].sort((a, b) => (typeof a === 'number' && typeof b === 'number' ? a - b : String(a).localeCompare(String(b))));
    } else if (vals.length === list.length && vals.every((x) => deepEqual(x, vals[0]))) {
      v = vals[0];
    }
    f = fillAuto(f, specs, k, v);
  }
  return f;
}

// nameKeyOf is the first name key other than name that the form has.
export function nameKeyOf(schema: Schema, specByKey: Map<string, Spec>): string | undefined {
  return Array.isArray(schema['x-ngcdb-name-keys'])
    ? (schema['x-ngcdb-name-keys'] as string[]).find((k) => k !== 'name' && specByKey.has(k))
    : undefined;
}

export function Placement({ host, schema, relTypes, specByKey, setForm, onPick }: {
  host: Host;
  schema: Schema;
  relTypes: RelType[];
  specByKey: Map<string, Spec>;
  setForm: Dispatch<SetStateAction<FormState>>;
  onPick(p: PlacementPick | null): void;
}) {
  const relName = schema['x-ngcdb-placed-via'];
  const rt = typeof relName === 'string' ? relTypes.find((r) => r.name === relName) : undefined;
  const hostTypes = rt?.to_types || [];
  const nameKey = nameKeyOf(schema, specByKey);
  const [hosts, setHosts] = useState<CI[] | null>(null);
  const [loadError, setLoadError] = useState('');
  const [hostId, setHostId] = useState('');
  const [picked, setPicked] = useState<string[]>([]);

  useEffect(() => {
    if (!rt) return;
    Promise.all(hostTypes.map((t) => host.api<CI[]>('/cis?' + new URLSearchParams({ type: t, limit: String(CI_LIMIT) }))))
      .then((lists) => setHosts(lists.flat().filter((x) => x.status !== 'retired').sort((a, b) => a.name.localeCompare(b.name))))
      .catch((e) => setLoadError((e as Error).message));
  }, [host, rt?.name]); // hostTypes follows rt

  if (!rt) return null;
  const chosen = hosts?.find((x) => x.id === hostId);
  const svcs = chosen ? servicesOf(chosen) : null;

  const choose = (id: string) => {
    setHostId(id);
    setPicked([]);
    const c = hosts?.find((x) => x.id === id);
    onPick(c ? { rel: rt.name, hostId: c.id, hostName: c.name } : null);
    if (c) setForm((f) => fillEmpty(f, specByKey, 'environment', effectiveOf(c, 'environment')));
  };
  const toggle = (svc: Service) => {
    if (!chosen) return;
    const next = picked.includes(svc.name) ? picked.filter((n) => n !== svc.name) : [...picked, svc.name];
    setPicked(next);
    const list = next.map((n) => (svcs || []).find((s) => s.name === n)).filter((s): s is Service => !!s);
    setForm((f) => applyPicks(f, specByKey, nameKey, list, effectiveOf(chosen, 'environment')));
  };

  const env = (x: CI) => { const v = effectiveOf(x, 'environment'); return v === undefined ? '' : ' · ' + scalarText(v); };
  return (
    <section className="r-card">
      <div className="r-card-head"><h2>Runs on</h2></div>
      <div className="form-grid">
        <div className="field form-field">
          <label htmlFor="place-on">{words(rt.name)} <span className="r-sub">{hostTypes.join(' / ')}</span></label>
          <select id="place-on" value={hostId} disabled={!hosts} onChange={(e) => choose(e.target.value)} aria-describedby="place-on-help">
            <option value="">{hosts ? '(not now)' : loadError ? '(could not load)' : 'Loading…'}</option>
            {(hosts || []).map((x) => <option key={x.id} value={x.id}>{x.name} ({x.type}{env(x)})</option>)}
          </select>
          <div id="place-on-help" className="help">{loadError ? 'Could not load hosts: ' + loadError : 'Optional: adds an intended ' + words(rt.name) + ' relationship.'}</div>
        </div>
      </div>
      {chosen ? (
        svcs && svcs.length ? (
          <div className="svc-pick">
            <div className="label">Services on {chosen.name}: pick one or more to fill in the form (several make one component)</div>
            <ul className="svc-list">
              {svcs.map((svc) => {
                const on = picked.includes(svc.name);
                const sub = [svc.process, svc.listen_ports?.length ? 'port ' + svc.listen_ports.join(', ') : '', svc.package ? svc.package + ' ' + (svc.version || '') : svc.version, svc.state].filter(Boolean).join(' · ');
                return (
                  <li key={svc.name}>
                    <button type="button" className={'btn svc-btn' + (on ? ' is-picked' : '')} aria-pressed={on} onClick={() => toggle(svc)}>
                      <span>{svc.display_name || svc.name}</span>
                      <span className="sub">{sub}</span>
                    </button>
                  </li>
                );
              })}
            </ul>
          </div>
        ) : (
          <p className="r-quiet">
            {svcs
              ? chosen.name + "'s agent reports no services other than the operating system's own. Type the name below."
              : 'No services reported for ' + chosen.name + ' (ngcdb-agent reports them on Windows, and on Linux with systemd). Type the name below.'}
          </p>
        )
      ) : null}
    </section>
  );
}
