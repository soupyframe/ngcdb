// SPDX-License-Identifier: AGPL-3.0-only

// Sign-in: through the server's provider when it has one, with the API
// token form folded under it, or by pasting an API token. A token is tried
// against GET /api/types before it is kept, so a wrong one is reported
// here, not on the first page.
import { useEffect, useRef, useState, type FormEvent } from 'react';
import { AuthError, api, setToken, signInURL, type APIError, type SignInConfig } from './api';

export interface SignInMessage {
  text: string;
  error: boolean; // false: just news, such as having signed out
}

export function SignIn({ message, config, hash, onSignedIn }: {
  message: SignInMessage | null;
  config: SignInConfig;
  hash: string; // the page to come back to
  onSignedIn(): void;
}) {
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  const button = useRef<HTMLAnchorElement>(null);

  useEffect(() => {
    document.title = 'Sign in · ngcdb';
    (config.sign_in ? button.current : input.current)?.focus();
  }, [config.sign_in]);

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    const t = input.current?.value.trim() || '';
    if (!t) return;
    setBusy(true);
    setToken(t);
    try {
      await api('/types');
    } catch (e) {
      setToken('');
      setBusy(false);
      setError(e instanceof AuthError ? 'That token was rejected. Check it and try again.'
        : (e as APIError).status === 403 ? 'That token is valid but lacks the "read" scope.' : (e as Error).message);
      input.current?.focus();
      return;
    }
    onSignedIn();
  };

  const form = (
    <>
      <p id="token-help">
        Paste your API token. It stays in this browser tab only and is sent as a bearer token to the API. A token
        with only the read scope can browse but not edit.
      </p>
      <form onSubmit={submit}>
        {error ? <div id="token-error" className="error-box" role="alert">{error}</div> : null}
        <div className="field">
          <label htmlFor="token">API token</label>
          <input ref={input} id="token" type="password" autoComplete="off" spellCheck={false} required
            aria-describedby={'token-help' + (error ? ' token-error' : '')} />
        </div>
        <button type="submit" className={'btn' + (config.sign_in ? '' : ' btn-primary')} disabled={busy}>
          {config.sign_in ? 'Use this token' : 'Sign in'}
        </button>
      </form>
      <p className="muted small">
        No token? An administrator creates one on the Tokens page, or on the server with <code>ngcdb token create</code>.
      </p>
    </>
  );

  return (
    <main id="main" className="signin-page" tabIndex={-1}>
      <div className="signin card">
        <div className="signin-brand" aria-hidden="true">ng</div>
        <h1>Sign in to ngcdb</h1>
        {message ? <div className={message.error ? 'error-box' : 'notice'} role={message.error ? 'alert' : 'status'}>{message.text}</div> : null}
        {config.sign_in ? (
          <>
            <a ref={button} className="btn btn-primary signin-sso" href={signInURL(hash)}>Sign in with {config.provider || 'single sign-on'}</a>
            <details className="signin-token">
              <summary>Use an API token instead</summary>
              <div className="signin-token-body">{form}</div>
            </details>
          </>
        ) : form}
      </div>
    </main>
  );
}
