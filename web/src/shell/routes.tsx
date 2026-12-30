// SPDX-License-Identifier: AGPL-3.0-only

// Hash routing. The server only serves static files, so every page is
// #/<path>?<query>. route() maps a hash to the page to draw, the area it
// belongs to (the icon rail) and the menu entry to mark (the list beside
// the rail).
import type { ReactNode } from 'react';
import type { Host } from '../host';
import { IngestRuns } from '../IngestRuns';
import { WhatIf } from '../whatif/WhatIf';
import { Types } from '../types/Types';
import { TypeDetail } from '../types/TypeDetail';
import { CIPage } from '../ci/CIPage';
import { CIFormPage } from '../ciform/CIForm';
import { CIList } from '../cis/CIList';
import { Overview } from '../overview/Overview';
import { Packages } from '../packages/Packages';
import { Contexts } from '../contexts/Contexts';
import { ContextDetail } from '../contexts/ContextDetail';
import { ContextFormPage } from '../contexts/ContextForm';
import { Prefixes } from '../ipam/Prefixes';
import { VLANs } from '../ipam/VLANs';
import { VLANFormPage } from '../ipam/VLANForm';
import { Ranges } from '../ipam/Ranges';
import { RangeFormPage } from '../ipam/RangeForm';
import { PrefixFormPage } from '../ipam/PrefixForm';
import { PrefixMapPage } from '../ipam/PrefixMap';
import { Addresses } from '../ipam/Addresses';
import { AddressFormPage } from '../ipam/AddressForm';
import { Resolve } from '../ipam/Resolve';
import { Unknown } from '../ipam/Unknown';
import { Unseen } from '../ipam/Unseen';
import { Compliance } from '../compliance/Compliance';
import { PolicyEditorPage } from '../compliance/PolicyEditor';
import { AuditLog } from '../audit/AuditLog';
import { Tokens } from '../tokens/Tokens';
import { People } from '../people/People';
import { AddHostPage } from '../hosts/AddHost';
import { Account } from '../account/Account';
import { TokenFormPage } from '../tokens/TokenForm';
import { KnownErrors } from '../known/KnownErrors';
import { KnownErrorFormPage } from '../known/KnownErrorForm';
import { ChangeRequests } from '../cr/ChangeRequests';
import { ChangeRequestFormPage } from '../cr/ChangeRequestForm';
import { Proposals } from '../proposals/Proposals';
import { Dependencies } from '../dependencies/Dependencies';

export type Area = 'cis' | 'impact' | 'ipam' | 'changes' | 'known' | 'compliance' | 'ingest' | 'model' | 'audit' | 'tokens' | 'people' | 'account';

export interface Route {
  area: Area;
  // nav is the menu entry the page belongs to ('cis:vm', 'ipam:vlans'),
  // or '' for none. A CI page marks its type once the snapshot says it.
  nav: string;
  // id is the page's subject from the path (a type name, a CI id), or ''.
  id: string;
  // ci is set on a CI's own pages, so the menu can mark its type.
  ci?: string;
  page: ((host: Host) => ReactNode) | null; // null: not found
  notFound?: string;
}

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export function parseHash(hash: string): { parts: string[]; query: URLSearchParams } {
  const raw = hash.replace(/^#/, '') || '/';
  const i = raw.indexOf('?');
  const p = i < 0 ? raw : raw.slice(0, i);
  const q = i < 0 ? '' : raw.slice(i + 1);
  let parts: string[];
  try {
    parts = p.split('/').filter(Boolean).map(decodeURIComponent);
  } catch {
    parts = [];
  }
  return { parts, query: new URLSearchParams(q) };
}

// ciListNav is the menu entry a CI list's filters belong to.
export function ciListNav(query: URLSearchParams): string {
  const type = query.get('type') || '';
  if (query.get('drift') === '1') return 'attn:drift';
  return query.get('status') === 'stale' && !type ? 'attn:stale' : 'cis:' + type;
}

export function route(parts: string[], query: URLSearchParams): Route {
  const [a, b, c] = parts;
  const r = (area: Area, nav: string, page: (host: Host) => ReactNode, id = ''): Route => ({ area, nav, id, page });

  if (parts.length === 0 || a === 'home') return r('cis', 'home', (h) => <Overview host={h} />);
  if (a === 'cis') {
    if (b === 'new') return r('cis', 'cis:' + (query.get('type') || ''), (h) => <CIFormPage key={h.id} host={h} />);
    if (b) {
      if (!UUID_RE.test(b)) return { area: 'cis', nav: '', id: '', page: null, notFound: 'Not a CI id' };
      const route = c === 'edit' ? r('cis', '', (h) => <CIFormPage key={h.id} host={h} />, b) : r('cis', '', (h) => <CIPage key={h.id} host={h} />, b);
      return { ...route, ci: b };
    }
    return r('cis', ciListNav(query), (h) => <CIList host={h} />);
  }
  if (a === 'packages') return r('cis', 'packages', (h) => <Packages host={h} />);
  if (a === 'proposals') return r('cis', 'attn:proposals', (h) => <Proposals host={h} />);
  if (a === 'dependencies') return r('cis', 'attn:dependencies', (h) => <Dependencies host={h} />);
  if (a === 'impact') return r('impact', 'impact', (h) => <WhatIf host={h} />);
  if (a === 'ipam') {
    if (b === 'vlans') {
      if (c === 'new') return r('ipam', 'ipam:vlans', (h) => <VLANFormPage key={h.id} host={h} />);
      if (c && parts[3] === 'edit') return r('ipam', 'ipam:vlans', (h) => <VLANFormPage key={h.id} host={h} />, c);
      return r('ipam', 'ipam:vlans', (h) => <VLANs host={h} />);
    }
    if (b === 'addresses') {
      if (c === 'new') return r('ipam', 'ipam:addresses', (h) => <AddressFormPage key={h.id} host={h} />);
      if (c && parts[3] === 'edit') return r('ipam', 'ipam:addresses', (h) => <AddressFormPage key={h.id} host={h} />, c);
      return r('ipam', 'ipam:addresses', (h) => <Addresses host={h} />);
    }
    if (b === 'ranges') {
      if (c === 'new') return r('ipam', 'ipam:ranges', (h) => <RangeFormPage key={h.id} host={h} />);
      if (c && parts[3] === 'edit') return r('ipam', 'ipam:ranges', (h) => <RangeFormPage key={h.id} host={h} />, c);
      return r('ipam', 'ipam:ranges', (h) => <Ranges host={h} />);
    }
    if (b === 'resolve') return r('ipam', 'ipam:resolve', (h) => <Resolve host={h} />);
    if (b === 'unknown') return r('ipam', 'ipam:unknown', (h) => <Unknown host={h} />);
    if (b === 'unseen') return r('ipam', 'ipam:unseen', (h) => <Unseen host={h} />);
    if (b === 'prefixes' && c === 'new') return r('ipam', 'ipam:prefixes', (h) => <PrefixFormPage key={h.id} host={h} />);
    if (b === 'prefixes' && c && parts[3] === 'map') return r('ipam', 'ipam:prefixes', (h) => <PrefixMapPage key={h.id} host={h} />, c);
    if (b === 'prefixes' && c && parts[3] === 'edit') return r('ipam', 'ipam:prefixes', (h) => <PrefixFormPage key={h.id} host={h} />, c);
    return r('ipam', 'ipam:prefixes', (h) => <Prefixes host={h} />);
  }
  if (a === 'compliance') {
    const nav = query.get('view') === 'cis' ? 'compliance:cis' : 'compliance:policies';
    if (b && c === 'edit') return r('compliance', '', (h) => <PolicyEditorPage key={h.id} host={h} />, b);
    if (b === 'new') return r('compliance', 'compliance:new', (h) => <PolicyEditorPage key={h.id} host={h} />);
    return r('compliance', nav, (h) => <Compliance host={h} />);
  }
  if (a === 'change-requests') {
    if (b === 'new') return r('changes', 'changes', (h) => <ChangeRequestFormPage key={h.id} host={h} />);
    if (b && c === 'edit') return r('changes', 'changes', (h) => <ChangeRequestFormPage key={h.id} host={h} />, b);
    return r('changes', 'changes', (h) => <ChangeRequests host={h} />);
  }
  if (a === 'known-errors') {
    if (b === 'new') return r('known', 'known', (h) => <KnownErrorFormPage key={h.id} host={h} />);
    if (b && c === 'edit') return r('known', 'known', (h) => <KnownErrorFormPage key={h.id} host={h} />, b);
    return r('known', 'known', (h) => <KnownErrors host={h} />);
  }
  if (a === 'ingest') {
    const s = query.get('status') || '';
    return r('ingest', 'ingest:' + s, (h) => <IngestRuns host={h} />);
  }
  if (a === 'types') {
    if (b) return r('model', 'types', (h) => <TypeDetail host={h} />, b);
    return r('model', 'types', (h) => <Types host={h} />);
  }
  if (a === 'contexts') {
    if (b === 'new') return r('model', 'contexts', (h) => <ContextFormPage key={h.id} host={h} />);
    if (b && c === 'edit') return r('model', 'contexts', (h) => <ContextFormPage key={h.id} host={h} />, b);
    if (b) return r('model', 'contexts', (h) => <ContextDetail key={h.id} host={h} />, b);
    return r('model', 'contexts', (h) => <Contexts host={h} />);
  }
  if (a === 'audit') return r('audit', 'audit', (h) => <AuditLog host={h} />);
  if (a === 'tokens') {
    if (b === 'new') return r('tokens', 'tokens', (h) => <TokenFormPage host={h} />);
    return r('tokens', 'tokens', (h) => <Tokens host={h} />);
  }
  if (a === 'people') return r('people', 'people', (h) => <People host={h} />);
  if (a === 'hosts' && b === 'new') return r('cis', '', (h) => <AddHostPage host={h} />);
  if (a === 'account') return r('account', 'account', (h) => <Account host={h} />);
  return { area: 'cis', nav: '', id: '', page: null, notFound: 'Page not found' };
}
