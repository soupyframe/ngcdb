// SPDX-License-Identifier: AGPL-3.0-only

// The commands that install ngcdb-agent on a host and enrol it
// (cmd/ngcdb-agent/README.md, "Install"). Running one again is safe: a
// host enrolled with this server keeps its enrolment and only gets this
// server's build; one enrolled with another server enrols again.

// AgentBuilds is GET /api/agent: the agent builds this server holds.
export interface AgentBuilds {
  version: string;
  builds: { os: string; arch: string; file: string; size: number; sha256?: string }[];
}

export interface Install {
  url: string;
  token: string;
  // builds the host may fetch from the server; none means the binary has to
  // be on the host already.
  builds: AgentBuilds['builds'];
}

// serverURL is the origin of what someone typed, or null when it isn't an
// http(s) address of a server (a path or credentials are refused).
export function serverURL(s: string): string | null {
  let u: URL;
  try {
    u = new URL(s.trim());
  } catch {
    return null;
  }
  if ((u.protocol !== 'https:' && u.protocol !== 'http:') || u.username || u.password) return null;
  if (u.pathname !== '/' || u.search || u.hash) return null;
  return u.origin;
}

// shQuote and psQuote make any text one literal word of sh and PowerShell.
export function shQuote(s: string): string {
  return "'" + s.replace(/'/g, "'\\''") + "'";
}
export function psQuote(s: string): string {
  return "'" + s.replace(/['\u2018\u2019\u201a\u201b]/g, '$&$&') + "'";
}

const UNAME: Record<string, string> = { amd64: 'x86_64', arm64: 'aarch64' };

// linuxScript is run as root. The token reaches curl on stdin and the agent
// in its environment, never as an argument, which `ps` shows everyone. The
// body is a function, so sh has read all of it before anything runs.
export function linuxScript({ url, token, builds }: Install): string {
  const mine = builds.filter((b) => b.os === 'linux' && UNAME[b.arch]);
  const fetch = mine.length ? [
    '  case "$(uname -m)" in',
    ...mine.map((b) => `    ${UNAME[b.arch]}) file=${shQuote(b.file)} ;;`),
    '    *) echo "no ngcdb-agent build for $(uname -m)" >&2; exit 1 ;;',
    '  esac',
    '  command -v curl >/dev/null || { echo "curl is needed" >&2; exit 1; }',
    '  printf \'header = "Authorization: Bearer %s"\\n\' "$TOKEN" |',
    '    curl -fsS --config - -o "$BIN.new" "$URL/api/v1/agent/$file"',
    '  chmod 755 "$BIN.new"',
    '  "$BIN.new" version',
    '  mv -f "$BIN.new" "$BIN"',
  ] : [
    '  [ -x "$BIN" ] || { echo "copy the ngcdb-agent binary to $BIN first" >&2; exit 1; }',
  ];
  return [
    "sudo sh <<'NGCDB'",
    'set -eu',
    'URL=' + shQuote(url),
    'TOKEN=' + shQuote(token),
    'BIN=/usr/local/bin/ngcdb-agent',
    'main() {',
    '  command -v systemctl >/dev/null || { echo "systemd is needed" >&2; exit 1; }',
    ...fetch,
    // enrol writes the URL as given, indented JSON; an origin needs no
    // escaping. A host enrolled with another server (one rebuilt, or moved
    // to https) enrols again: that one's token is no use here.
    '  CFG=/etc/ngcdb-agent/agent.json',
    "  PAT=$(printf '\"url\": \"%s\"' \"$URL\")",
    '  if grep -qsF "$PAT" "$CFG"; then',
    '    echo "already enrolled with this server: keeping it"',
    '  else',
    '    if [ -e "$CFG" ]; then echo "enrolled with another server: enrolling with this one"; fi',
    '    NGCDB_ENROL_TOKEN="$TOKEN" "$BIN" enrol -force -url "$URL"',
    '  fi',
    "  cat > /etc/systemd/system/ngcdb-agent.service <<'UNIT'",
    '[Unit]',
    'Description=ngcdb host agent',
    'Wants=network-online.target',
    'After=network-online.target',
    '',
    '[Service]',
    'ExecStart=/usr/local/bin/ngcdb-agent run',
    'Restart=on-failure',
    'RestartSec=60',
    '',
    '[Install]',
    'WantedBy=multi-user.target',
    'UNIT',
    '  systemctl daemon-reload',
    '  systemctl enable ngcdb-agent',
    '  systemctl restart ngcdb-agent',
    '  echo "ngcdb-agent is running"',
    '}',
    'main </dev/null',
    'NGCDB',
  ].join('\n');
}

// windowsScript is pasted into an elevated PowerShell (5.1 or later). One
// block, so a failure stops the rest of it.
export function windowsScript({ url, token, builds }: Install): string {
  const mine = builds.find((b) => b.os === 'windows' && b.arch === 'amd64');
  const fetch = mine ? [
    '  [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12',
    "  $ProgressPreference = 'SilentlyContinue'",
    '  New-Item -ItemType Directory -Force $dir | Out-Null',
    '  Invoke-WebRequest -UseBasicParsing "$url/api/v1/agent/' + mine.file + '" -Headers @{ Authorization = "Bearer $token" } -OutFile $new',
    '  & $new version',
    "  if ($LASTEXITCODE) { throw 'The download is not a working ngcdb-agent.' }",
    '  if ($svc) { Stop-Service ngcdb-agent }',
    '  Move-Item -Force $new $exe',
  ] : [
    '  if (-not (Test-Path $exe)) { throw "Copy the ngcdb-agent binary to $exe first." }',
  ];
  return [
    '& {',
    "  $ErrorActionPreference = 'Stop'",
    '  $url = ' + psQuote(url),
    '  $token = ' + psQuote(token),
    '  $me = [Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()',
    "  if (-not $me.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { throw 'Run this in PowerShell as administrator.' }",
    "  $dir = Join-Path $env:ProgramFiles 'ngcdb-agent'",
    "  $exe = Join-Path $dir 'ngcdb-agent.exe'",
    "  $new = Join-Path $dir 'ngcdb-agent.new.exe'",
    '  $svc = Get-Service ngcdb-agent -ErrorAction SilentlyContinue',
    ...fetch,
    "  $cfg = Join-Path $env:ProgramData 'ngcdb-agent\\agent.json'",
    '  $enrolled = if (Test-Path $cfg) { (Get-Content -Raw $cfg | ConvertFrom-Json).url }',
    '  if ($enrolled -eq $url) {',
    "    'already enrolled with this server: keeping it'",
    '  } else {',
    "    if ($enrolled) { 'enrolled with another server: enrolling with this one' }",
    '    $env:NGCDB_ENROL_TOKEN = $token',
    '    try { & $exe enrol -force -url $url } finally { Remove-Item Env:NGCDB_ENROL_TOKEN }',
    "    if ($LASTEXITCODE) { throw 'Enrolment failed.' }",
    '  }',
    '  if ($svc) { Restart-Service ngcdb-agent } else { & $exe service install }',
    '}',
  ].join('\n');
}

// ansibleVars are the ngcdb.cmdb.agent role's variables.
export function ansibleVars({ url, token }: Install, version: string): string {
  const release = /^v?\d/.test(version) ? version.replace(/^v/, '') : '';
  return [
    'ngcdb_agent_version: "' + release + '"' + (release ? '' : '  # the release to install'),
    'ngcdb_agent_url: "' + url + '"',
    'ngcdb_agent_enrol_token: "' + token + '"  # keep it in Vault',
  ].join('\n');
}
