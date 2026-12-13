// SPDX-License-Identifier: AGPL-3.0-only

import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import type { Host } from '../host';
import type { Token } from '../tokens/model';
import { AddHostPage, enrolledSince, hostTypes, tokenName } from './AddHost';
import { ansibleVars, linuxScript, psQuote, serverURL, shQuote, windowsScript } from './script';

const BUILDS = [
  { os: 'linux', arch: 'amd64', file: 'ngcdb-agent_linux_amd64', size: 1 },
  { os: 'linux', arch: 'arm64', file: 'ngcdb-agent_linux_arm64', size: 1 },
  { os: 'windows', arch: 'amd64', file: 'ngcdb-agent_windows_amd64.exe', size: 1 },
];
const TYPES = [
  { name: 'application', attribute_schema: {} },
  { name: 'endpoint', attribute_schema: { 'x-ngcdb-address-via': 'listens_on' } },
  { name: 'vm', attribute_schema: { 'x-ngcdb-inventory': true } },
];
const INSTALL = { url: 'https://ngcdb.example.com', token: 'ngcdb_enrol_test', builds: BUILDS };

describe('install commands', () => {
  it('takes only the address of a server', () => {
    expect(serverURL(' https://ngcdb.example.com/ ')).toBe('https://ngcdb.example.com');
    expect(serverURL('http://192.0.2.10:8080')).toBe('http://192.0.2.10:8080');
    for (const bad of ['', 'ngcdb.example.com', 'ftp://ngcdb.example.com', 'https://a:b@ngcdb.example.com', 'https://ngcdb.example.com/x', 'https://ngcdb.example.com/?a=1', 'javascript:alert(1)']) {
      expect(serverURL(bad)).toBeNull();
    }
  });

  it('quotes text as one literal word', () => {
    expect(shQuote("a'b$(x)")).toBe("'a'\\''b$(x)'");
    expect(psQuote("a'b$x")).toBe("'a''b$x'");
    expect(psQuote('a’b')).toBe("'a’’b'"); // PowerShell ends a string at a curly quote too
  });

  it('fetches the build for the host with the token off the command line', () => {
    const s = linuxScript(INSTALL);
    expect(s).toContain("x86_64) file='ngcdb-agent_linux_amd64' ;;");
    expect(s).toContain("aarch64) file='ngcdb-agent_linux_arm64' ;;");
    expect(s.match(/ngcdb_enrol_test/g)).toHaveLength(1);
    expect(s).toContain("TOKEN='ngcdb_enrol_test'");
    expect(s).toContain('--config -');
    const w = windowsScript(INSTALL);
    expect(w).toContain('$url/api/v1/agent/ngcdb-agent_windows_amd64.exe');
    expect(w.match(/ngcdb_enrol_test/g)).toHaveLength(1);
  });

  it('keeps an enrolment with this server and replaces one with another', () => {
    const s = linuxScript(INSTALL);
    expect(s).toContain(`PAT=$(printf '"url": "%s"' "$URL")`);
    expect(s).toContain('if grep -qsF "$PAT" "$CFG"; then');
    expect(s).toContain('"$BIN" enrol -force -url "$URL"');
    const w = windowsScript(INSTALL);
    expect(w).toContain('(Get-Content -Raw $cfg | ConvertFrom-Json).url');
    expect(w).toContain('if ($enrolled -eq $url) {');
    expect(w).toContain('& $exe enrol -force -url $url');
  });

  it('asks for the binary to be copied when the server has no build', () => {
    const none = { ...INSTALL, builds: [] };
    expect(linuxScript(none)).not.toContain('curl');
    expect(linuxScript(none)).toContain('copy the ngcdb-agent binary to $BIN first');
    expect(windowsScript(none)).not.toContain('Invoke-WebRequest');
    expect(windowsScript(none)).toContain('Copy the ngcdb-agent binary to $exe first.');
  });

  it('gives the role its variables', () => {
    expect(ansibleVars(INSTALL, 'v0.1.28').split('\n')[0]).toBe('ngcdb_agent_version: "0.1.28"');
    expect(ansibleVars(INSTALL, 'dev').split('\n')[0]).toBe('ngcdb_agent_version: ""  # the release to install');
  });
});

const at = (s: number) => new Date(Date.UTC(2026, 10, 25, 9, 0, s)).toISOString();
const hostToken = (name: string, s: number, over: Partial<Token> = {}): Token =>
  ({ id: name, name: 'agent:' + name, scopes: ['ingest'], created_at: at(s), grant: { source: 'agent', scope: { host: name } }, ...over });

describe('model', () => {
  it('finds the types an agent sends from the schema', () => {
    expect(hostTypes(TYPES)).toEqual(['endpoint', 'vm']);
  });

  it('names a token by the minute', () => {
    expect(tokenName(new Date(2026, 10, 25, 9, 5))).toBe('enrol-20261125-0905');
  });

  it('lists hosts enrolled since, with the run each sent after', () => {
    const tokens = [
      hostToken('old', 1), hostToken('app01', 20), hostToken('app02', 30),
      hostToken('cluster', 25, { grant: { source: 'proxmox', scope: { host: 'cluster' } } }),
      { id: 'e', name: 'enrol', scopes: ['enrol'], created_at: at(10), grant: { source: 'agent' } },
    ];
    const run = (id: string, host: string, s: number) => ({ id, status: 'succeeded', scope: { host }, started_at: at(s) });
    const rows = enrolledSince(tokens, [run('r3', 'old', 40), run('r2', 'app01', 22), run('r1', 'app02', 5)], at(10));
    expect(rows.map((r) => [r.host, r.run?.id])).toEqual([['app02', undefined], ['app01', 'r2']]);
  });
});

type Api = (path: string, opts?: { method: string; body?: any }) => Promise<unknown>;

function hostFor(over: Record<string, unknown> = {}) {
  const tokens: Token[] = [];
  const api = vi.fn<Api>(async (path, opts) => {
    if (opts?.method === 'DELETE') return {};
    if (path in over) {
      if (over[path] instanceof Error) throw over[path];
      return over[path];
    }
    if (path === '/me') return { id: 'me', name: 'ada', scopes: ['read', 'write', 'admin'], created_at: at(0) };
    if (path === '/types') return TYPES;
    if (path === '/agent') return { version: 'v0.1.28', builds: BUILDS };
    if (path === '/tokens' && opts) return { id: 'e1', name: opts.body.name, scopes: ['enrol'], created_at: at(10), expires_at: '2099-01-01T00:00:00Z', secret: 'ngcdb_enrol_secret' };
    if (path === '/tokens') return tokens;
    if (path.startsWith('/ingest-runs')) return [{ id: 'r1', status: 'succeeded', scope: { host: 'app01' }, started_at: at(22) }];
    throw new Error('unexpected ' + path);
  });
  const host = { api, id: '', query: new URLSearchParams(), go: vi.fn(), ask: vi.fn(async () => true), changed: vi.fn(), setActiveList: vi.fn() } as unknown as Host;
  return { host, api, tokens, changed: host.changed as ReturnType<typeof vi.fn> };
}

describe('AddHostPage', () => {
  beforeEach(() => { location.hash = '#/hosts/new'; });

  const make = async () => fireEvent.click(await screen.findByRole('button', { name: 'Show the install commands' }));

  it('makes an expiring enrolment token for the host types and shows the commands', async () => {
    const h = hostFor();
    render(<AddHostPage host={h.host} />);
    fireEvent.change(await screen.findByLabelText('Server address'), { target: { value: 'https://ngcdb.example.com/' } });
    await make();
    const script = await screen.findByText(/TOKEN='ngcdb_enrol_secret'/);
    expect(script.textContent).toContain("URL='https://ngcdb.example.com'");
    const body = h.api.mock.calls.find((c) => c[1]?.method === 'POST')![1]!.body;
    expect(body).toMatchObject({ scopes: ['enrol'], grant: { source: 'agent', types: ['endpoint', 'vm'] }, source: 'ui' });
    expect(Date.parse(body.expires_at) - Date.now()).toBeLessThanOrEqual(86400000);
    expect(location.hash).toBe('#/hosts/new');

    fireEvent.click(screen.getByRole('tab', { name: 'Windows' }));
    expect(screen.getByText(/\$token = 'ngcdb_enrol_secret'/)).toBeTruthy();
    expect(await screen.findByText(/None yet/)).toBeTruthy();
  });

  it('lists a host once it enrols, and has the shell read its CIs again after its first run', async () => {
    const h = hostFor();
    render(<AddHostPage host={h.host} />);
    await make();
    await screen.findByText(/None yet/);
    h.tokens.push(hostToken('app01', 20), hostToken('app02', 30));
    document.dispatchEvent(new Event('visibilitychange'));
    expect(await screen.findByText('app01')).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Find its CI' }).getAttribute('href')).toBe('#/cis?q=app01');
    expect(screen.getByText(/waiting for its first report/)).toBeTruthy();
    expect(h.changed).toHaveBeenCalledTimes(1);
  });

  it('refuses an address with a path, and warns about plain http', async () => {
    const h = hostFor();
    render(<AddHostPage host={h.host} />);
    const url = await screen.findByLabelText('Server address');
    fireEvent.change(url, { target: { value: 'http://192.0.2.10:8080' } });
    expect(screen.getByText(/This is not https/)).toBeTruthy();
    fireEvent.change(url, { target: { value: 'https://ngcdb.example.com/app' } });
    await make();
    expect(await screen.findByText(/with no path/)).toBeTruthy();
    expect(h.api.mock.calls.some((c) => c[1]?.method === 'POST')).toBe(false);
  });

  it('works with a server that has no builds', async () => {
    const h = hostFor({ '/agent': new Error('404: not found') });
    render(<AddHostPage host={h.host} />);
    await make();
    expect(await screen.findByText(/copy the binary from the release/)).toBeTruthy();
  });

  it('hides the commands once the token is revoked', async () => {
    const h = hostFor();
    render(<AddHostPage host={h.host} />);
    await make();
    fireEvent.click(await screen.findByRole('button', { name: 'Revoke the token' }));
    expect(await screen.findByText('The enrolment token is revoked')).toBeTruthy();
    expect(screen.queryByText(/ngcdb_enrol_secret/)).toBeNull();
    expect(h.api).toHaveBeenCalledWith('/tokens/e1?source=ui', { method: 'DELETE' });
  });

  it('tells anyone else to ask an administrator', async () => {
    const h = hostFor({ '/me': { id: 'me', name: 'eddie', scopes: ['read', 'write'], created_at: at(0) } });
    render(<AddHostPage host={h.host} />);
    expect(await screen.findByText(/Ask an administrator/)).toBeTruthy();
    expect(h.api.mock.calls.map((c) => c[0])).toEqual(['/me']);
  });
});
