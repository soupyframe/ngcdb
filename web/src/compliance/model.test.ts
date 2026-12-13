// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from 'vitest';
import {
  SEVERITIES, bySeverity, coveredTypes, filterText, filterWords, packageMatch, parseFilter, policySubjects, policyYAML, requireBody, requireProp,
  routeProblems, severityRank, typesBody, withSubject, type Row, type Subjects,
} from './model';
import type { CIType, RelType } from '../schema';

const none: Subjects = { attrs: new Map(), rels: new Map() };

describe('seen.<source> filters', () => {
  it('parse into a row and back', () => {
    const r = parseFilter('seen.collect-proxmox:ge:now-24h');
    expect(r).toEqual({ kind: '', rel: false, pkg: false, seen: true, key: 'collect-proxmox', op: 'ge', value: 'now-24h' });
    expect(filterText(r!)).toBe('seen.collect-proxmox:ge:now-24h');
    expect(filterText(parseFilter('seen.agent:missing')!)).toBe('seen.agent:missing');
  });

  it('take no equality and no capitals, as the server', () => {
    expect(parseFilter('seen.agent:eq:now')).toBeNull();
    expect(parseFilter('seen.Agent:exists')).toBeNull();
  });

  it('read in plain words', () => {
    expect(filterWords('seen.agent:ge:now-24h', none)).toBe('agent reported it since 24 hours ago');
    expect(filterWords('seen.agent:missing', none)).toBe('agent has never reported it');
  });

  it('start as the agent in the last day', () => {
    const blank: Row = { id: 1, kind: '', rel: false, pkg: false, seen: false, key: '', op: '', value: '' };
    const r = withSubject(blank, 'seen:', none);
    expect(filterText(r)).toBe('seen.agent:ge:now-24h');
  });

  it('compare no attribute', () => {
    expect(requireProp('seen.agent:ge:now-24h', { seen: { type: 'string' } })).toBeUndefined();
  });
});

describe('severity', () => {
  it('sorts most severe first, then by name, with none as medium', () => {
    const rows = [{ policy: 'b', severity: 'low' }, { policy: 'a' }, { policy: 'c', severity: 'critical' }, { policy: 'd', severity: 'medium' }];
    expect([...rows].sort(bySeverity).map((r) => r.policy)).toEqual(['c', 'a', 'd', 'b']);
    expect(severityRank('urgent')).toBe(SEVERITIES.length);
  });
  it('leaves the default out of YAML', () => {
    expect(policyYAML({ name: 'p', severity: 'high', selector: [], require: ['observed.os:exists'] })).toContain('severity: high\n');
    expect(policyYAML({ name: 'p', severity: 'medium', selector: [], require: ['observed.os:exists'] })).not.toContain('severity');
  });
});

const row = (id: number, f: string): Row => ({ id, ...parseFilter(f)! });

describe('types', () => {
  it('keep one type in type and several, sorted, in types', () => {
    expect(typesBody([])).toEqual({ type: '' });
    expect(typesBody(['vm'])).toEqual({ type: 'vm' });
    expect(typesBody(['vm', 'server', 'vm'])).toEqual({ type: '', types: ['server', 'vm'] });
    expect(coveredTypes({ type: 'vm' })).toEqual(['vm']);
    expect(coveredTypes({ types: ['server', 'vm'] })).toEqual(['server', 'vm']);
    expect(coveredTypes({})).toEqual([]);
  });

  it('offer the attributes and relationships of every covered type', () => {
    const t = (name: string, props: Record<string, unknown>) => ({ name, attribute_schema: { type: 'object', properties: props } }) as unknown as CIType;
    const types = [t('vm', { vcpus: { type: 'integer' } }), t('server', { serial: { type: 'string' } }), t('application', { owner_team: { type: 'string' } })];
    const rels = [{ name: 'runs_on', inverse_name: 'hosts', from_types: ['vm'], to_types: ['server'] }] as unknown as RelType[];
    const s = policySubjects(types, rels, ['vm', 'server']);
    expect([...s.attrs.keys()]).toEqual(['serial', 'vcpus']);
    expect([...s.rels.keys()]).toEqual(['hosts', 'runs_on']);
    expect([...policySubjects(types, rels, 'application').rels.keys()]).toEqual([]);
  });
});

describe('requirements with or', () => {
  it('split into require and require_any groups', () => {
    const reqs = [
      { id: 1, rows: [row(1, 'observed.os:exists')] },
      { id: 2, rows: [row(2, 'pkg.falcon-sensor:exists'), row(3, 'pkg.CrowdStrike Windows Sensor:exists')] },
      { id: 4, rows: [row(4, 'pkg.a:exists'), { ...row(5, 'pkg.b:exists'), key: '' }] },
    ];
    expect(requireBody(reqs)).toEqual({
      require: ['observed.os:exists', 'pkg.a:exists'],
      require_any: [['pkg.falcon-sensor:exists', 'pkg.CrowdStrike Windows Sensor:exists']],
    });
    expect(requireBody([{ id: 1, rows: [row(1, 'observed.os:exists')] }])).toEqual({ require: ['observed.os:exists'] });
  });

  it('render as YAML the server exports', () => {
    const y = policyYAML({
      name: 'edr-installed', severity: 'critical', type: '', types: ['server', 'vm'], selector: [], require: [],
      require_any: [['pkg.falcon-sensor:exists', "pkg.Vendor's Sensor:exists"]],
    });
    expect(y).toBe(`kind: policy
name: edr-installed
severity: critical
types: [server, vm]
require_any:
  - ['pkg.falcon-sensor:exists', 'pkg.Vendor''s Sensor:exists']
`);
    expect(policyYAML({ name: 'p', selector: [], require: [] })).toContain('require: []');
  });

  it('route a require_any problem to its row', () => {
    const rows = [row(7, 'observed.nokey:exists')];
    const r = routeProblems(['require_any: "observed.nokey:exists": no attribute "nokey" on types server, vm'], { selector: [], require: rows }, []);
    expect(r.rows.get(7)).toBe('no attribute "nokey" on types server, vm');
  });
});

describe('package names', () => {
  it('match as the server does, ignoring case', () => {
    const names = [{ name: 'CrowdStrike Windows Sensor', cis: 12 }, { name: 'CrowdStrike Device Control', cis: 3 }];
    expect(packageMatch(names, 'crowdstrike windows sensor ')).toEqual(names[0]);
    expect(packageMatch(names, 'CrowdStrike')).toBeUndefined();
  });
});
