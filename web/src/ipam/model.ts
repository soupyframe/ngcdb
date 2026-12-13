// SPDX-License-Identifier: AGPL-3.0-only

// The IPAM tables as the API returns them (internal/store/ipam.go), and the
// small rules the IPAM pages share. ngcdb is the source of truth for VLANs,
// prefixes, ranges and address records: all are
// edited here; `ngcdbctl ipam` imports and exports VLANs, prefixes and
// ranges as YAML.
import type { Schema } from '../schema';

export interface VLAN {
  id: string;
  vid: number;
  name: string;
  site: string;
  description: string;
  updated_at: string;
}

export interface Prefix {
  id: string;
  prefix: string;
  status: string;
  vlan_id: string | null;
  site: string; // where it is: its location
  description: string;
  // name, owner and gateway are the subnet's fields as iTop keeps them;
  // the gateway is never handed out.
  name?: string;
  owner?: string;
  gateway?: string | null;
  // used_percent: the share in child prefixes, ranges or used (lists).
  used_percent?: number;
  // scan flags the prefix for the network sweep; scanned_at is when a
  // scanner last reported it.
  scan?: boolean;
  // scanner_ci is the host whose ngcdb-agent scans it (none: a scan
  // token); seen counts the addresses the sweep saw in it (lists only).
  scanner_ci?: string | null;
  scanned_at?: string | null;
  seen?: number;
  // managed_by is the source that masters the prefix (an Azure subnet:
  // "azure"), "" or absent for prefixes people manage here. A managed
  // prefix is read-only: no edit, delete, allocation or new subnets.
  managed_by?: string;
  external_id?: string;
  updated_at: string;
}

// SeenAddress is a network sweep sighting: an address a source saw
// responding (GET /api/seen-addresses).
export interface SeenAddress {
  id: string;
  address: string;
  source: string;
  methods: string[];
  first_seen: string;
  last_seen: string;
}

export interface AddressRecord {
  id: string;
  address: string;
  status: string;
  ci_id: string | null;
  dns_name: string;
  description: string;
  updated_at: string;
}

// IPVia says where a CI holds an address: a record, or an attribute (key,
// kind and source).
export interface IPVia { from: string; key?: string; kind?: string; source?: string }
export interface IPUser { id: string; type: string; name: string; status: string; owner?: string; via?: IPVia[] }

export interface Resolved {
  ip: string;
  prefixes: Prefix[] | null;
  vlan?: VLAN;
  address?: AddressRecord;
  cis: IPUser[] | null;
}

// IPRange is a block of addresses kept as one record (GET /api/ip-ranges):
// a DHCP pool or a reserved block, never handed out.
export interface IPRange {
  id: string;
  start_address: string;
  end_address: string;
  status: string;
  name: string;
  description: string;
  size: string; // a decimal string: an IPv6 range may not fit a number
  updated_at: string;
}

export const RANGE_STATUSES = ['dhcp', 'reserved'];

export function rangeText(r: IPRange): string {
  return r.start_address + ' – ' + r.end_address;
}

export interface Usage {
  prefix: Prefix;
  size: number;
  used: number;
  // seen: addresses the sweep saw; unknown: those with no record and no
  // CI, outside DHCP ranges.
  seen?: number;
  unknown?: number;
  addresses: { address: string; record?: AddressRecord; cis: IPUser[] | null; seen?: SeenAddress[]; gateway?: boolean }[] | null;
  ranges?: IPRange[] | null;
  // used_percent: the share in child prefixes, ranges or used addresses.
  used_percent?: number;
}

// FreePrefixes is GET /api/prefixes/{id}/free-prefixes: the first free
// child prefixes of one length.
export interface FreePrefixes { prefix: Prefix; bits: number; prefixes: string[] | null }

// percentText rounds a share for display: one decimal below 10%.
export function percentText(pct: number): string {
  if (pct === 0) return '0%';
  if (pct < 0.1) return '<0.1%';
  return (pct < 10 ? pct.toFixed(1) : String(Math.round(pct))) + '%';
}

// childBits are the lengths offered for "find a free subnet" in p: from one
// bit longer than p, up to /30 (IPv4) or /64 (IPv6), at most 8 of them.
export function childBits(prefix: string): number[] {
  const [addr, len] = prefix.split('/');
  const bits = Number(len);
  const v6 = addr.includes(':');
  const max = v6 ? (bits < 64 ? 64 : 128) : 30;
  const out: number[] = [];
  for (let b = bits + 1; b <= max && out.length < 8; b++) out.push(b);
  return out;
}

// seenText says how and when the sweep last saw an address ("ping, ARP").
export function methodsText(seen: SeenAddress[]): string {
  const ms = [...new Set(seen.flatMap((s) => s.methods))].sort();
  return ms.map((m) => (m === 'icmp' ? 'ping' : m === 'arp' ? 'ARP' : m)).join(', ');
}

// lastSeen is the latest last_seen of an address's sightings.
export function lastSeen(seen: SeenAddress[]): string {
  return seen.reduce((a, s) => (s.last_seen > a ? s.last_seen : a), '');
}

export interface Free { prefix: Prefix; addresses: string[] | null }

export const ADDRESS_STATUSES = ['active', 'reserved', 'dhcp', 'deprecated'];
export const PREFIX_STATUSES = ['active', 'reserved', 'deprecated'];
export const UI_SOURCE = 'ui';
export const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export function vlanText(v: VLAN | undefined | null): string {
  return v ? v.vid + ' ' + v.name + (v.site ? ' (' + v.site + ')' : '') : '';
}

// hostOf drops a prefix length ("192.0.2.10/32" → "192.0.2.10").
export function hostOf(address: string): string {
  return String(address).split('/')[0];
}

export function resolveHref(ip: string): string {
  return '#/ipam/resolve?' + new URLSearchParams({ ip: hostOf(ip) });
}

export function viaText(v: IPVia): string {
  const how = [v.kind, v.source].filter(Boolean).join(', ');
  return (v.from === 'ip_address' ? 'address record' : v.from) + (v.key ? ' ' + v.key : '') + (how ? ' (' + how + ')' : '');
}

// isIPSchema reports whether a property schema holds IP addresses: format
// ipv4 or ipv6, directly or in every anyOf/oneOf branch that sets a format
// (as schema.Compiled.IPKeys reads it on the server).
export function isIPSchema(p: Schema | undefined): boolean {
  if (!p) return false;
  const ip = (f: unknown) => f === 'ipv4' || f === 'ipv6';
  if (ip(p.format)) return true;
  for (const k of ['anyOf', 'oneOf']) {
    const bs = p[k];
    if (!Array.isArray(bs)) continue;
    const fs = bs.map((b) => (b && typeof b === 'object' ? (b as Schema).format : undefined)).filter((f) => f !== undefined);
    if (fs.length && fs.every(ip)) return true;
  }
  return false;
}

// UnknownAddress is an address the network sweep saw responding that has
// no address record and no CI (GET /api/unknown-addresses).
export interface UnknownAddress {
  address: string;
  prefix: { id: string; prefix: string } | null;
  methods: string[];
  first_seen: string;
  last_seen: string;
  sightings: SeenAddress[];
}

// UnseenRecord is an address record in a swept prefix that nothing has
// answered from for a while (GET /api/unseen-records): likely stale.
export interface UnseenRecord {
  record: AddressRecord;
  prefix: { id: string; prefix: string };
  swept_since: string;
  last_seen: string | null;
  kept?: string; // the dismissal keeping it (kept=true lists)
}
