// SPDX-License-Identifier: AGPL-3.0-only

// Your account (#/account): who am I signed in as, and what may I do? A
// person, with the role their sign-in gave them, or an API token.
import { useEffect, useState, type ReactNode } from 'react';
import { Dash, KV, Time } from '../format';
import type { Host } from '../host';
import { ACCESS, accessLabel, accessOf, grantText } from '../tokens/model';
import { signInConfig } from '../shell/api';
import { Card, ErrorBox, Head } from '../ui/parts';
import { ROLES, isPerson, type Me } from './model';

export function Account({ host }: { host: Host }) {
  const [data, setData] = useState<{ me: Me; provider: string } | null>(null);
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    document.title = 'Your account · ngcdb';
    Promise.all([host.api<Me>('/me'), signInConfig()]).then(([me, c]) => setData({ me, provider: c.provider || '' }), setError);
  }, [host]);
  useEffect(() => {
    if (data) (document.querySelector('.react-page h1') as HTMLElement | null)?.focus({ preventScroll: true });
  }, [data]);

  if (error) return <ErrorBox error={error} />;
  if (!data) return <p className="loading" role="status">Loading your account…</p>;

  const { me, provider } = data;
  const person = isPerson(me);
  const role = ROLES[me.role || ''];
  const pairs: [string, ReactNode][] = person
    ? [
        ['Role', role ? <>{role.label}<div className="sub">{role.help}</div></> : <Dash />],
        ['Email', me.user?.email || <Dash />],
        ['In the history', <span className="mono">{'user:' + me.name}</span>],
        ['Signed in', <Time iso={me.created_at} />],
        ['Session ends', me.expires_at ? <Time iso={me.expires_at} /> : <Dash />],
      ]
    : [
        ['Access', <>{accessLabel(me)}<div className="sub">{ACCESS.find((a) => a.id === accessOf(me))?.help}</div></>],
        ...(me.grant ? [['May send', <span className="mono">{grantText(me.grant)}</span>] as [string, ReactNode]] : []),
        ['In the history', <span className="mono">{'token:' + me.name}</span>],
        ['Created', <Time iso={me.created_at} />],
        ['Expires', me.expires_at ? <Time iso={me.expires_at} /> : 'never'],
      ];
  return (
    <div className="r-page">
      <Head
        title={person ? me.user?.display_name || me.name : me.name}
        sub={person ? 'Signed in with ' + (provider || 'single sign-on') : 'Signed in with an API token'}
      />
      <Card>
        <KV pairs={pairs} />
      </Card>
      <p className="muted small">
        {person
          ? 'Your role comes from ' + (provider || 'the sign-in provider') + ' and is read when you sign in. If it has changed, sign out and in again.'
          : 'The token is kept in this browser tab only. Signing out forgets it here; the token itself stays valid.'}
      </p>
    </div>
  );
}
