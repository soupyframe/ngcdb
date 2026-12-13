// SPDX-License-Identifier: AGPL-3.0-only

// Placement proposals (GET /api/proposals) and dismissals
// (/api/dismissals): the services hosts report that no component claims.

export interface CIRef { id: string; type: string; name: string; status: string }

export interface ProposalHost extends CIRef {
  key: string; // dismisses the proposal on this host only
  environment?: unknown;
  entry: Record<string, unknown>; // the host's list entry (a service) as reported
}

export interface Proposal {
  key: string; // dismisses it everywhere
  type: string;
  relationship: string;
  list: string;
  name: string;
  display_name?: string;
  process?: string;
  hosts: ProposalHost[];
  components: ProposalComponent[]; // known by the name elsewhere: the hosts may be more of one
}

export interface ProposalComponent extends CIRef {
  environment?: unknown; // intended, else observed
}

export interface Proposals { proposals: Proposal[]; dismissed: number }

export interface Dismissal {
  id: string;
  queue: string;
  key: string;
  note: string;
  ci_id: string | null;
  actor: string;
  source: string;
  created_at: string;
}

export const QUEUE = 'placement';

// label is what people call a proposal's service.
export function label(p: { name: string; display_name?: string }): string {
  return p.display_name || p.name;
}

// envName is an environment value as text ('' when unset or not a string).
export function envName(v: unknown): string {
  return typeof v === 'string' ? v : '';
}

// componentLabel names a component of a proposal: with its environment
// when another component of the proposal has the same name, so that a
// staging and a dev "Orders DB" can be told apart.
export function componentLabel(p: Proposal, c: ProposalComponent): string {
  const env = envName(c.environment);
  const clash = p.components.some((o) => o.id !== c.id && o.name.toLowerCase() === c.name.toLowerCase());
  return clash && env ? c.name + ' (' + env + ')' : c.name;
}

// An Offer is one "Add hosts to a component" action of a proposal.
export interface Offer { component: ProposalComponent; label: string; hosts: ProposalHost[] }

// offers lists what the proposal's hosts may be added to: each component
// with the hosts in its own environment, or every host when none is (or
// the component has no environment). Components that match some hosts'
// environment come first.
export function offers(p: Proposal): Offer[] {
  const out = p.components.map((c) => {
    const env = envName(c.environment);
    const same = env ? p.hosts.filter((h) => envName(h.environment) === env) : [];
    return { component: c, label: componentLabel(p, c), hosts: same.length ? same : p.hosts, matched: same.length > 0 };
  });
  return out
    .sort((a, b) => Number(b.matched) - Number(a.matched))
    .map(({ component, label, hosts }) => ({ component, label, hosts }));
}

// newHref opens the CI form for the proposal, filled from its hosts.
export function newHref(p: Proposal): string {
  return '#/cis/new?' + new URLSearchParams({ type: p.type, proposal: p.key });
}

// describeKey reads a dismissal key ("<type>/<name>[@<host id>]").
export function describeKey(key: string): { type: string; name: string; host: string } {
  const at = key.lastIndexOf('@');
  const head = at < 0 ? key : key.slice(0, at);
  const slash = head.indexOf('/');
  return { type: head.slice(0, slash), name: head.slice(slash + 1), host: at < 0 ? '' : key.slice(at + 1) };
}

// A dismissal whose name holds a * is a pattern: it hides every service
// whose name or display name it matches, ignoring case, on every host
// (the server's store.GlobMatch; * matches any run of characters).
export function isPattern(name: string): boolean {
  return name.includes('*');
}

export function globMatch(pattern: string, s: string): boolean {
  const parts = pattern.split('*');
  if (parts.length === 1) return pattern === s;
  if (!s.startsWith(parts[0])) return false;
  let rest = s.slice(parts[0].length);
  const last = parts[parts.length - 1];
  for (const p of parts.slice(1, -1)) {
    const i = rest.indexOf(p);
    if (i < 0) return false;
    rest = rest.slice(i + p.length);
  }
  return rest.endsWith(last);
}

// matches reports whether a pattern (any case) hides a proposal.
export function matches(pattern: string, p: { name: string; display_name?: string }): boolean {
  const pat = pattern.trim().toLowerCase();
  return globMatch(pat, p.name.toLowerCase()) || (!!p.display_name && globMatch(pat, p.display_name.toLowerCase()));
}

// patternProblem says what is wrong with a pattern, or '' (the server
// checks the same).
export function patternProblem(pattern: string): string {
  const pat = pattern.trim();
  if (!isPattern(pat)) return 'Use * for any run of characters, as in "Microsoft Defender*".';
  if (pat.includes('@')) return 'A pattern applies to every host: leave out @.';
  if (pat.replaceAll('*', '').length < 3) return 'Give at least three characters besides *.';
  return '';
}

// suggestPattern is a starting pattern for a proposal: its display name
// without a trailing "(…)" or version, then *.
export function suggestPattern(p: { name: string; display_name?: string }): string {
  const base = (p.display_name || p.name).replace(/\s*\(.*\)\s*$/, '').replace(/[\s._-]*v?\d[\d.]*$/i, '').trim();
  return (base || p.name) + '*';
}
