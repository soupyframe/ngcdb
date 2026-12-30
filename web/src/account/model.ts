// SPDX-License-Identifier: AGPL-3.0-only

// Who is signed in, as GET /api/me says (internal/api.Me): an API token, or
// a person with a role from the sign-in provider.
import { accessLabel, type Token } from '../tokens/model';

export interface Me extends Token {
  kind?: 'token' | 'user'; // absent from a server without sign-in: a token
  role?: 'reader' | 'editor' | 'admin' | '';
  user?: { id: string; handle: string; display_name: string; email: string };
}

export const ROLES: Record<string, { label: string; help: string }> = {
  reader: { label: 'Reader', help: 'Sees everything, changes nothing.' },
  editor: { label: 'Editor', help: 'Sees and edits everything except tokens.' },
  admin: { label: 'Administrator', help: 'Sees and edits everything, and manages tokens and people.' },
};

export function isPerson(me: Me): boolean {
  return me.kind === 'user';
}

// whoLabel names who is signed in on one line.
export function whoLabel(me: Me): string {
  if (!isPerson(me)) return 'token ' + me.name + ' (' + accessLabel(me) + ')';
  const role = ROLES[me.role || '']?.label;
  return (me.user?.display_name || me.name) + (role ? ' (' + role + ')' : '');
}
