// SPDX-License-Identifier: AGPL-3.0-only

// The UI's shell: sign-in, the two-tier menu (icon rail and the area's
// list), the search box, hash routing, the j/k/Enter keys, the theme and
// the confirmation dialog. Each page is drawn with a Host (../host.ts) and
// drawn afresh on every navigation, so a page reads its view from
// host.query once, when it mounts.
import { Component, useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import type { ActiveList, Host } from '../host';
import { AuthError, NO_SIGN_IN, api, endSession, setSession, setToken, signInConfig, token, usesSession } from './api';
import { allCIs, clearCaches, whoAmI } from './data';
import { whoLabel, type Me } from '../account/model';
import { parseHash, route } from './routes';
import { Menu, Rail, hasMenu } from './Nav';
import { Search, type SearchHandle } from './Search';
import { SignIn, type SignInMessage } from './SignIn';
import { AskDialog, type AskOpts } from './Ask';

const THEME_KEY = 'ngcdb:theme';

function currentTheme(): 'light' | 'dark' {
  const set = document.documentElement.dataset.theme;
  if (set === 'light' || set === 'dark') return set;
  return window.matchMedia?.('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
}

// PageBoundary shows a page's render error in place of the page, so the
// menu and search keep working.
class PageBoundary extends Component<{ children: ReactNode }, { error: Error | null }> {
  state = { error: null as Error | null };
  static getDerivedStateFromError(error: Error) {
    return { error };
  }
  render() {
    if (this.state.error) {
      return (
        <div className="error-box" role="alert">
          <strong>Could not show this page. </strong>{this.state.error.message}
        </div>
      );
    }
    return this.props.children;
  }
}

export function App() {
  // null until it is known whether the browser holds a session.
  const [signedIn, setSignedIn] = useState<boolean | null>(() => (token() ? true : null));
  const [signinCfg, setSigninCfg] = useState(NO_SIGN_IN);
  const [signinMsg, setSigninMsg] = useState<SignInMessage | null>(null);
  const [hash, setHash] = useState(() => location.hash);
  const [gen, setGen] = useState(0); // bumped per navigation: the page is drawn afresh
  const [version, setVersion] = useState(0); // bumped after a write: the menu counts are read again
  const [flash, setFlash] = useState('');
  const [asking, setAsking] = useState<{ opts: AskOpts; resolve(ok: boolean): void } | null>(null);
  const [theme, setTheme] = useState(currentTheme);
  const [said, setSaid] = useState('');
  const [me, setMe] = useState<Me | null>(null);

  const pendingFlash = useRef('');
  const activeList = useRef<ActiveList | null>(null);
  const search = useRef<SearchHandle>(null);
  const genRef = useRef(gen);
  genRef.current = gen;

  const announce = useCallback((msg: string) => {
    setSaid('');
    // A fresh text after a tick makes screen readers read it again.
    setTimeout(() => setSaid(msg), 50);
  }, []);

  const reroute = useCallback(() => {
    activeList.current = null;
    setFlash(pendingFlash.current);
    pendingFlash.current = '';
    setHash(location.hash);
    setGen((g) => g + 1);
  }, []);

  useEffect(() => {
    window.addEventListener('hashchange', reroute);
    return () => window.removeEventListener('hashchange', reroute);
  }, [reroute]);

  // A tab without a token is signed in if the browser holds a session,
  // which only the server can say (the cookie is HttpOnly). It is not asked
  // where sign-in is off.
  useEffect(() => {
    let live = true;
    (async () => {
      const cfg = await signInConfig();
      if (!live) return;
      setSigninCfg(cfg);
      if (token()) return;
      if (!cfg.sign_in) {
        setSignedIn(false);
        return;
      }
      setSession(true);
      try {
        await whoAmI();
        if (live) setSignedIn(true);
      } catch (e) {
        setSession(false);
        if (!live) return;
        if (!(e instanceof AuthError)) setSigninMsg({ text: (e as Error).message, error: true });
        setSignedIn(false);
      }
    })();
    return () => { live = false; };
  }, []);

  // Who is signed in decides what the rail offers (Tokens, for an admin).
  useEffect(() => {
    if (!signedIn) {
      setMe(null);
      return;
    }
    let live = true;
    whoAmI().then((m) => { if (live) setMe(m); }, () => { /* the page reports it */ });
    return () => { live = false; };
  }, [signedIn]);

  // go navigates to a hash and shows msg there. It draws the page again
  // when the hash is already current (a save that stays on the same page).
  // A message means something was written, so the cached data is dropped.
  const go = useCallback((to: string, msg?: string) => {
    pendingFlash.current = msg || '';
    if (msg) {
      clearCaches();
      setVersion((v) => v + 1);
    }
    if (location.hash === to) reroute();
    else location.hash = to;
  }, [reroute]);

  // leave returns this tab to the sign-in page. It ends nothing on the server.
  const leave = useCallback((msg: SignInMessage | null) => {
    setToken('');
    setSession(false);
    clearCaches();
    setSigninMsg(msg);
    setSignedIn(false);
  }, []);

  const ask = useCallback((opts: AskOpts) => new Promise<boolean>((resolve) => setAsking({ opts, resolve })), []);

  const signOut = async () => {
    let text = 'You are signed out.';
    if (usesSession()) {
      try {
        await endSession();
      } catch (e) {
        await ask({ title: 'Could not sign out', body: (e as Error).message + ' You are still signed in.' });
        return;
      }
      text = 'You are signed out of ngcdb. You may still be signed in to ' + (signinCfg.provider || 'the sign-in provider') + '.';
    }
    leave({ text, error: false });
    if (location.hash && location.hash !== '#/') location.hash = '#/';
  };

  // A session belongs to the browser, not the tab: another tab may have
  // signed out, or signed in as someone else. Coming back here checks, so
  // the page never shows one person and acts as another.
  const meID = me?.id;
  useEffect(() => {
    if (!signedIn) return;
    const check = () => {
      if (document.visibilityState !== 'visible' || !usesSession()) return;
      whoAmI.clear();
      whoAmI().then((m) => {
        if (!usesSession()) return;
        setMe(m);
        if (meID && m.id !== meID) {
          clearCaches();
          setVersion((v) => v + 1);
          reroute();
        }
      }, (e) => {
        if (e instanceof AuthError && usesSession()) leave({ text: e.message, error: true });
      });
    };
    document.addEventListener('visibilitychange', check);
    return () => document.removeEventListener('visibilitychange', check);
  }, [signedIn, meID, reroute, leave]);

  // Keys: "/" focuses the search box; on a page with a list, j/k or the
  // arrow keys move the selected row and Enter opens it. Keys typed into a
  // field, or with a modifier, are left alone.
  useEffect(() => {
    const onKey = (ev: KeyboardEvent) => {
      if (!signedIn || ev.defaultPrevented || ev.ctrlKey || ev.metaKey || ev.altKey) return;
      const t = ev.target;
      if (t instanceof Element && (t.closest('input, textarea, select, [contenteditable], dialog') || (ev.key === 'Enter' && t.closest('a, button, summary')))) return;
      if (ev.key === '/') {
        ev.preventDefault();
        search.current?.focus();
        return;
      }
      const list = activeList.current;
      if (!list || !list.el.isConnected) return;
      if (ev.key === 'j' || ev.key === 'ArrowDown') { ev.preventDefault(); list.move(1); }
      else if (ev.key === 'k' || ev.key === 'ArrowUp') { ev.preventDefault(); list.move(-1); }
      else if (ev.key === 'Enter') { ev.preventDefault(); list.open(); }
    };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  }, [signedIn]);

  useEffect(() => {
    const mq = window.matchMedia?.('(prefers-color-scheme: dark)');
    const sync = () => setTheme(currentTheme());
    mq?.addEventListener('change', sync);
    return () => mq?.removeEventListener('change', sync);
  }, []);

  const toggleTheme = () => {
    const next = currentTheme() === 'dark' ? 'light' : 'dark';
    document.documentElement.dataset.theme = next;
    try { localStorage.setItem(THEME_KEY, next); } catch { /* not persisted */ }
    setTheme(next);
    announce(next + ' theme');
  };

  const { parts, query } = useMemo(() => parseHash(hash), [hash]);
  const r = useMemo(() => route(parts, query), [parts, query]);

  // A fresh host per navigation, as each page reads its view once.
  const host = useMemo<Host>(() => {
    const mine = gen;
    return {
      query,
      id: r.id,
      // A rejected token or an ended session returns to the sign-in page;
      // other errors are the page's to show.
      api: <T,>(path: string, opts?: { method: string; body?: unknown }) => api<T>(path, opts).catch((e) => {
        if (e instanceof AuthError && genRef.current === mine) leave({ text: e.message, error: true });
        throw e;
      }),
      setActiveList: (list) => { activeList.current = list; },
      cis: <T,>() => allCIs().then((all) => ({ cis: all.cis as unknown as T[], truncated: all.truncated })),
      changed: () => { clearCaches(); setVersion((v) => v + 1); },
      go,
      ask,
    };
  }, [gen, query, r.id, go, ask, leave]);

  if (signedIn === null) return <p className="loading" role="status">Loading…</p>;
  if (!signedIn) {
    return (
      <SignIn message={signinMsg} config={signinCfg} hash={hash} onSignedIn={() => {
        setSigninMsg(null);
        setSignedIn(true);
        reroute();
      }} />
    );
  }

  let page: ReactNode;
  if (r.page) page = r.page(host);
  else {
    document.title = 'Not found · ngcdb';
    page = (
      <>
        <h1>{r.notFound}</h1>
        <p><a href={r.notFound === 'Not a CI id' ? '#/cis' : '#/'}>{r.notFound === 'Not a CI id' ? 'Go to the CI list' : 'Go to the overview'}</a></p>
      </>
    );
  }

  const menu = hasMenu(r.area);
  return (
    <>
      <a className="skip-link" href="#main" onClick={(e) => { e.preventDefault(); document.getElementById('main')?.focus(); }}>Skip to content</a>
      <div className={'app' + (menu ? ' has-menu' : '')}>
        <Rail area={r.area} admin={!!me?.scopes?.includes('admin')} who={me ? whoLabel(me) : ''} theme={theme} onTheme={toggleTheme} onSignOut={signOut} />
        {menu ? <Menu area={r.area} nav={r.nav} ci={r.ci} version={version} /> : null}
        <div className="app-col">
          <header className="app-head">
            <Search ref={search} go={(to) => (location.hash === to ? reroute() : (location.hash = to))} />
            <div className="app-keys" aria-label="Keyboard shortcuts">
              <span><kbd>/</kbd> search</span>
              <span><kbd>j</kbd> <kbd>k</kbd> move</span>
              <span><kbd>Enter</kbd> open</span>
            </div>
          </header>
          <main id="main" tabIndex={-1}>
            {flash ? <div className="flash" role="status">{flash}</div> : null}
            <PageBoundary key={gen}>
              <div className="react-page">{page}</div>
            </PageBoundary>
          </main>
        </div>
      </div>
      {asking ? (
        <AskDialog opts={asking.opts} onDone={(ok) => {
          asking.resolve(ok);
          setAsking(null);
        }} />
      ) : null}
      <div id="announcer" className="visually-hidden" role="status" aria-live="polite">{said}</div>
    </>
  );
}
