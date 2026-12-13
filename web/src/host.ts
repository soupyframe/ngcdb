// SPDX-License-Identifier: AGPL-3.0-only

// What the shell (src/shell/App.tsx) hands a page when it draws one. The
// shell keeps the sign-in, the menu, search, routing and the keys; a page
// only draws its part of <main>.

// ActiveList is the shell's handle on the page's list: j/k and Enter call
// it while el is in the document.
export interface ActiveList {
  el: Element;
  move(delta: number): void;
  open(): void;
}

export interface Host {
  // api calls GET /api<path> as whoever is signed in (a token or a person)
  // and returns the decoded body. It throws an Error with a message fit to
  // show; when the token is rejected or the session has ended the shell has
  // already returned to the sign-in page. opts makes it a write: method and
  // a JSON body. A write they may not make throws with a message that says so.
  api<T>(path: string, opts?: { method: string; body?: unknown }): Promise<T>;
  // query is the hash's query string when the page was opened.
  query: URLSearchParams;
  // id is the page's subject from the path (a type name, a CI id), or ''.
  id: string;
  setActiveList(list: ActiveList | null): void;
  // cis is the shell's shared snapshot of up to 5000 CIs (GET /api/cis,
  // the API's largest page), cached until a write; truncated is true when
  // there may be more.
  cis<T>(): Promise<{ cis: T[]; truncated: boolean }>;
  // changed drops the shell's cached CI snapshot and redraws the sidebar
  // counts, after a write.
  changed(): void;
  // go navigates to a hash, with an optional message shown on that page.
  go(hash: string, flash?: string): void;
  // ask shows the shell's confirmation dialog; true if confirmed.
  ask(opts: { title: string; body: string; confirmLabel: string; danger?: boolean }): Promise<boolean>;
}

// The hash is "#/<path>?<query>". These keep the path and change the query.

function splitHash(): { path: string; query: URLSearchParams } {
  const raw = location.hash.replace(/^#/, '') || '/';
  const i = raw.indexOf('?');
  return i < 0 ? { path: raw, query: new URLSearchParams() } : { path: raw.slice(0, i), query: new URLSearchParams(raw.slice(i + 1)) };
}

function hashWith(changes: Record<string, string>): string {
  const { path, query } = splitHash();
  for (const [k, v] of Object.entries(changes)) {
    if (v) query.set(k, v);
    else query.delete(k);
  }
  const s = query.toString();
  return '#' + path + (s ? '?' + s : '');
}

// replaceParams updates the URL without a history entry or a re-route
// (replaceState fires no hashchange), so the view stays shareable.
export function replaceParams(changes: Record<string, string>): void {
  history.replaceState(null, '', hashWith(changes));
}

// pushParams adds a history entry, so Back returns to the previous view
// (the shell re-routes on that hashchange and mounts the page again).
export function pushParams(changes: Record<string, string>): void {
  history.pushState(null, '', hashWith(changes));
}
