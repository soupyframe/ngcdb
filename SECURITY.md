# Security policy

## Reporting a vulnerability

Please report vulnerabilities privately through GitHub's
[private vulnerability reporting](https://docs.github.com/en/code-security/security-advisories/guidance-on-reporting-and-writing-information-about-vulnerabilities/privately-reporting-a-security-vulnerability)
on this repository (**Security** tab, **Report a vulnerability**). Do not open
a public issue or pull request for it.

Include what you found, the version or commit, how to reproduce it, and what
an attacker could do with it. We aim to acknowledge a report within a week
and to agree a disclosure date with you once a fix is ready.

## Supported versions

Fixes go to `master` and into the next release; run the latest release.

## What ngcdb assumes

Knowing these helps judge whether something is a vulnerability:

- ngcdb is an internal tool for an operations team. Every API caller holds a
  named bearer token or a session from signing in through an OpenID Connect
  provider (off unless configured). Both have the `read`, `write` and `admin`
  scopes (for people: the roles reader, editor and admin); there are no finer
  permissions for people. Whoever has `write` can change any CI, type,
  context or policy, and that is by design. That includes the variables
  Ansible gets from the inventory (config contexts and intended values, which
  may hold templates), so treat `write` as control over every host those
  playbooks run on: give it to people, not to programs that only report.
  `admin` adds managing tokens and people, and reading the history of tokens,
  people and sessions.
- A role is read at sign-in and lasts for that session (8 hours by default):
  taking a role away at the provider doesn't end a session already open.
  An administrator ends it, or disables the person, on the People page
  (or with `ngcdb user` on the server); both hold from the next request.
- API tokens aren't tied to a person: disabling someone doesn't stop a
  token they hold. Revoke it too.
- A session is an HttpOnly cookie. Requests that change something must pass
  a cross-origin check when they use it; a bearer token wins over it.
- Host agents hold `ingest` tokens instead: one source, one scope (their
  host) and a list of item types, nothing else. An `enrol` token can only
  issue those, one per host, and cannot replace a host's active token. A
  `collect` token, for a collector, can only send its own source's observed
  data, for any scope, and that source's prefixes. A
  `report` token, for a monitoring system, can only report its own source's
  failures and ask for impact. Any of them may also ask who it is
  (`GET /api/me`) and fetch the ngcdb-agent builds (`GET /api/agent`). A
  way around these limits is a scope bypass.
- Hosts run the agent they fetch from the server as root (or LocalSystem),
  so the server and the connection to it must be trusted: use TLS.
- Tokens and session secrets are stored as SHA-256 hashes. Only `/healthz`,
  `/readyz`, the web UI's static files and the sign-in routes (`/auth/…`)
  answer without one; `GET /auth/config` says whether sign-in is on and the
  provider's name, nothing else.
- `GET /metrics` answers without a token too: counts and timings about
  the server (requests by route, ingest runs by source name, the database
  pool, the version), no CI data. Block it at the public proxy
  (docs/deploy.md). The OpenTelemetry export, when configured, carries SQL
  statement text (values are bind parameters, not in the text), request
  paths (with CI IDs), ingest scopes (agents' host names) and log lines
  (with who made each request and from which address); send it only to a
  collector you trust.
- The server is meant to sit behind TLS (a reverse proxy or load
  balancer); it does not terminate TLS itself.
- Everything a CMDB holds is sensitive to some degree (hostnames,
  addresses, installed package versions). Treat read tokens accordingly.

Reports we especially want: authentication or scope bypass, a way to alter
or erase `change_log`, SQL injection, and cross-site scripting in the web UI.
