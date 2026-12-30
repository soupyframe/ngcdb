# Deploying ngcdb

How to release ngcdb, install it on a Docker host, put TLS in front of it,
back it up, upgrade it and roll an upgrade back. Everything here uses the
files in `deploy/` and the release workflow; nothing is specific to one site.

## What a release is

Pushing a tag `vX.Y.Z` runs `.github/workflows/release.yml`:

- the unit tests, then
- the server image, `ghcr.io/soupyframe/ngcdb:X.Y.Z` (also `X.Y` and
  `latest`), for linux/amd64 and linux/arm64. It holds `ngcdb`, `ngcdbctl`,
  `collect-azure`, `collect-proxmox` (run as compose services, below) and a
  copy of `schema-packs/`;
- binaries on the GitHub release, with `SHA256SUMS`: `ngcdb`, `ngcdbctl`,
  `ngcdb-agent` (Linux and Windows), `ngcdb-mcp` (Linux, Windows and macOS), `collect-proxmox`, `collect-azure`,
  and the compose bundle a host needs to run the image (below).

A tag with a suffix (`v0.2.0-rc.1`) is a pre-release: its image gets only
its own tag, never `latest`. The release's notes are its section of
[CHANGELOG.md](../CHANGELOG.md), which also lists the migrations each
release brings; [releasing.md](releasing.md) is the checklist for cutting
one.

### Checking a release

The image and `SHA256SUMS` are signed with [Sigstore](https://www.sigstore.dev/)
by the release workflow itself (keyless: no key to leak, the signature
names the workflow and the tag). With [cosign](https://docs.sigstore.dev/cosign/system_config/installation/):

```bash
cosign verify ghcr.io/soupyframe/ngcdb:$V \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity "https://github.com/soupyframe/ngcdb/.github/workflows/release.yml@refs/tags/v$V"
```

```bash
cosign verify-blob SHA256SUMS --bundle SHA256SUMS.sigstore.json \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity "https://github.com/soupyframe/ngcdb/.github/workflows/release.yml@refs/tags/v$V"
```

then `sha256sum -c --ignore-missing SHA256SUMS` checks the files against
it. The image also carries its build provenance and an SBOM
(`docker buildx imagetools inspect ghcr.io/soupyframe/ngcdb:$V --format
'{{ json .Provenance }}'`, or `.SBOM`). 0.2.0 and earlier are not
signed.

Every binary and the server report their build: `ngcdb version`,
`ngcdb-agent version`, `ngcdbctl version` (which also asks the server), and
`GET /api/version` (any token). `scripts/release.sh v0.1.0` builds the same
binaries locally into `dist/`.

The repository, its releases and the image are public: a host needs no
GitHub account, token or `docker login` to install or upgrade.

## Install

The host needs Docker with the compose plugin (2.24 or later, for the
collectors' env files). Each release has a bundle,
`ngcdb-compose_vX.Y.Z.tar.gz`: `docker-compose.yml`, `.env.example` (naming
that release's image), `backup.sh`, `restore.sh` and the collectors' env
examples. Nothing is built on the host.

If the host ran ngcdb before, take that deployment down first, in its
directory, with `docker compose down -v` (or `docker volume rm` its
`<project>_pgdata`; back it up first if you want the data). A new
deployment in a directory of the same name gets the same project name and
would start on the old database, which refuses the new `POSTGRES_PASSWORD`;
the bootstrap token would do nothing there either. `docker volume ls`
should list no `ngcdb_pgdata` before you start.

Make the directory and download the release into it (set `V` to the
release you install):

```bash
sudo install -d -m 700 -o "$USER" /opt/ngcdb && cd /opt/ngcdb
```

```bash
V=0.1.46
```

```bash
curl -fLO "https://github.com/soupyframe/ngcdb/releases/download/v$V/ngcdb-compose_v$V.tar.gz"
```

```bash
curl -fLO "https://github.com/soupyframe/ngcdb/releases/download/v$V/SHA256SUMS"
```

```bash
sha256sum -c --ignore-missing SHA256SUMS && tar -xzf "ngcdb-compose_v$V.tar.gz" --strip-components=1
```

Make the settings file and set the two secrets in it: `POSTGRES_PASSWORD`,
and `NGCDB_BOOTSTRAP_TOKEN`, which becomes the `admin` token on the first
start (at least 20 characters). Keep both in your password store too.

```bash
install -m 600 .env.example .env
```

```bash
openssl rand -base64 32 | tr -d '/+=' | sed 's/^/ngcdb_/'
```

Behind a TLS proxy on the same host, also set `NGCDB_BIND=127.0.0.1`; with
a proxy container (Traefik), see "Behind Traefik" before starting. Then start
it. The server applies its migrations at start; `/readyz` answers 200 when
it is up:

```bash
docker compose up -d
```

```bash
curl -fsS --retry 30 --retry-delay 2 --retry-all-errors http://127.0.0.1:8080/readyz
```

```bash
docker compose exec server ngcdb version
```

Open the web UI, sign in with the bootstrap token, and apply the schema on
the Types page (Check for updates, then Apply). Make yourself an admin token
with an expiry on the Tokens page (or turn on sign-in, below) and keep the
bootstrap token for emergencies.

Add a nightly backup to the crontab of the user that runs Docker, and copy
the `backups/` directory off the host:

```
17 2 * * * /opt/ngcdb/backup.sh -k 14 >/dev/null
```

`.env.example` lists every setting; after changing `.env`, run
`docker compose up -d` again. Keep local changes to the compose file in a
`docker-compose.override.yml` beside it, so an upgrade can replace the file.

## Upgrade

In the deployment directory, **back up first**: the new version may migrate
the database, and an older one can't read that (see "Rolling back").

```bash
./backup.sh -l before-0.1.46
```

The upgrade itself is the image: point `.env` at the new version, pull and
start it (`V` the new release):

```bash
sed -i "s|^NGCDB_IMAGE=.*|NGCDB_IMAGE=ghcr.io/soupyframe/ngcdb:$V|" .env
```

```bash
docker compose pull && docker compose up -d
```

A collector service (`collect-azure`, `collect-proxmox`) is behind a
profile, so a plain `docker compose up -d` only moves it to the new image
when `.env` names its profile in `COMPOSE_PROFILES` ("Collectors"). One
started with `--profile` and not named there keeps running the old image.
`docker compose config --services` lists what compose manages: the
collectors you run should be in it.

Take the new release's bundle too, so `docker-compose.yml` and the scripts
match the image (a release may fix `backup.sh` or `restore.sh`, or add a
service). Download and check it as in "Install", then unpack it over the
deployment and start again. It replaces `docker-compose.yml`, the scripts
and the examples; it has no `.env` and no override, so your settings and
your own changes (networks and labels for a proxy, mounts, extra flags in
`docker-compose.override.yml`, which compose reads on top of
`docker-compose.yml`) stay. Compare its `.env.example` with your `.env` for
new settings.

```bash
sha256sum -c --ignore-missing SHA256SUMS && tar -xzf "ngcdb-compose_v$V.tar.gz" --strip-components=1
```

```bash
docker compose up -d
```

Wait for `/readyz` as above, check the version with `docker compose exec
server ngcdb version`, and apply schema updates on the Types page if it
offers any.

A deployment made by the Ansible playbook of v0.1.27 and earlier has the same
layout, project name and database volume, so upgrade it the same way in its
directory (`/opt/ngcdb` unless `ngcdb_dir` said otherwise). Its nightly backup
cron job keeps working. The playbook could set another project name
(`ngcdb_compose_project`): if yours did, add `COMPOSE_PROJECT_NAME=<name>` to
`.env` before anything else, or compose starts an empty second deployment.

## TLS

The server speaks plain HTTP. Agents and people send bearer tokens, so put
a TLS proxy in front of it and publish the port on loopback only
(`NGCDB_BIND=127.0.0.1` in `.env`). Any proxy works; with nginx:

```nginx
server {
    listen 443 ssl;
    http2 on;
    server_name ngcdb.example.local;
    ssl_certificate     /etc/ssl/ngcdb/fullchain.pem;
    ssl_certificate_key /etc/ssl/ngcdb/privkey.pem;
    ssl_protocols TLSv1.2 TLSv1.3;

    # The server accepts request bodies up to 32 MiB (package snapshots).
    client_max_body_size 32m;

    # Prometheus metrics are unauthenticated: scrape them on the server's
    # own port, not through the public name.
    location = /metrics { return 404; }

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto https;
        proxy_read_timeout 120s;
    }
}
server {
    listen 80;
    server_name ngcdb.example.local;
    return 301 https://$host$request_uri;
}
```

### Behind Traefik

With a proxy that runs as a container (Traefik, Caddy) on a Docker network
of its own, don't publish the port: join the server to the proxy's network
and keep it on the project's `default` network too, where Postgres and the
collectors are. In `docker-compose.override.yml`:

```yaml
services:
  server:
    ports: !reset []
    networks: [default, traefik]
    labels:
      - traefik.enable=true
      # Route over the proxy's network: with two networks, Traefik may
      # otherwise pick the other address and answer 502 now and then.
      - traefik.docker.network=traefik
      - traefik.http.routers.ngcdb.rule=Host(`ngcdb.example.com`)
      - traefik.http.routers.ngcdb.entrypoints=websecure
      - traefik.http.routers.ngcdb.tls.certresolver=letsencrypt
      - traefik.http.services.ngcdb.loadbalancer.server.port=8080

networks:
  traefik:
    external: true
```

`/metrics` is unauthenticated: keep it off the public router, for example
with `Host(\`ngcdb.example.com\`) && !Path(\`/metrics\`)` as the rule,
and scrape it from inside (see "Monitoring ngcdb").

`traefik` is the proxy's network name; the entrypoint and certificate
resolver are the ones your Traefik defines. If you give Postgres and the
server a network of their own instead of `default`, every collector service
needs it too (see "Collectors", below).

Clients (`ngcdbctl`, `ngcdb-agent`, the collectors, the Ansible collection)
trust the operating system's certificate store. With an internal CA, add it
to the store on each host that calls ngcdb (on Linux `SSL_CERT_FILE` also
points Go programs at a bundle). Then use the `https://` URL everywhere,
including in agent enrolment.

## What is kept, and for how long

ngcdb deletes two kinds of record by itself, hourly:

| What | Kept | Setting |
|---|---|---|
| Ingest runs (the Ingest runs page) | 14 days; the newest run of each collector and scope always | `NGCDB_INGEST_RUN_RETENTION` |
| Change-log rows that only record what a collector observed: attribute values, packages, observed relationships | 365 days | `NGCDB_OBSERVED_CHANGE_RETENTION` |

Each takes days (`30d`) or hours (`720h`); `0` keeps forever. Everything
else in the change log is kept forever: what people changed (intended
values, status, owner, tags, declared relationships), change requests,
known errors, policies, IPAM, types, config contexts, tokens and users. CIs
themselves are never deleted, only retired. A backup keeps whatever it held
when it was taken.

## Database connections

The server keeps a pool of at most 4 connections to PostgreSQL, or one
per CPU if it has more. Each request takes one for as long as its SQL
runs; an ingest run holds one for its whole transaction. That is enough
for some 1,000 agents reporting every 10 minutes alongside people and
collectors: the `ngcdb_db_pool_*` metrics show how many are in use and
how long requests waited for one. PostgreSQL's own limit (100 by
default) is far above it.

Every SQL statement the server runs is cancelled after **60 seconds**
(PostgreSQL's `statement_timeout`), so a runaway query can't hold a
connection and its locks for good; the request answers 500 and the log
says `canceling statement due to statement timeout`. The slowest
statements ngcdb runs on purpose take seconds.

Both are parameters of `DATABASE_URL`, set in `docker-compose.yml`:
`pool_max_conns=10` for a larger pool, `statement_timeout=120s` for a
longer timeout (`0` for none). To change them without editing the
bundle's file, put the whole variable in a `docker-compose.override.yml`
beside it:

```yaml
services:
  server:
    environment:
      DATABASE_URL: postgres://ngcdb:${POSTGRES_PASSWORD}@postgres:5432/ngcdb?sslmode=disable&pool_max_conns=10
```

## Backups and restore

`backup.sh` dumps the database with `pg_dump` (custom format) into
`backups/` beside it, checks that `pg_restore` can read the dump to its end,
and removes dumps older than `-k` days that have the same label. So a nightly
run (label `scheduled`) never removes a `before-<version>` dump: delete those
yourself once you won't go back to that version. Copy that directory off the host (or back the
whole host up, for example with Proxmox Backup Server); a backup on the same
disk as the database is not enough.

`restore.sh FILE` replaces the whole database with a dump. It restores into a
second database while the server keeps running, and only when that has worked
stops the server, swaps the two and starts it again, so the server is down for
seconds and a damaged dump changes nothing. It asks first (`-y` skips the
question).

The database it replaced is kept beside the new one, under a name it prints
(`ngcdb_replaced_<time>`). `./restore.sh -u ngcdb_replaced_<time>` puts it
back. Nothing removes it, so once the restored one is right, drop it to free
the space:

```bash
docker compose exec postgres dropdb -U ngcdb ngcdb_replaced_<time>
```

The disk must hold both for a while; `restore.sh` refuses if less is free than
the live database takes. If you can't make room and don't need the live
database, stop the server and drop it yourself first
(`docker compose exec postgres dropdb -U ngcdb ngcdb`), then restore.

Both scripts read
`docker-compose.override.yml` as `docker compose` does, so the server comes
back with your proxy settings. Try a restore on a spare host or
compose project once, so the first one is not during an outage. In a project
of its own, on another port (take it down with `down -v` afterwards, with the
same project name). With a proxy override (Traefik labels), do this in a
copy of the bundle in another directory, without the override, or the test
server joins the proxy under the same router:

```bash
COMPOSE_PROJECT_NAME=ngcdb-restore-test NGCDB_PORT=18090 docker compose up -d
```

```bash
COMPOSE_PROJECT_NAME=ngcdb-restore-test ./restore.sh backups/ngcdb-…-scheduled.dump
```

## Rolling back an upgrade

Migrations only go forward and run when the server starts, so a new version
may change the database in ways an older one cannot read. Roll back by
restoring the dump taken before the upgrade:

1. In `.env`, set `NGCDB_IMAGE` back to the old version.
2. `./restore.sh backups/ngcdb-…-before-<new version>.dump`

Changes made between the upgrade and the rollback are lost; collectors
report observed data again on their next run.

## Managing tokens

A token with the `admin` scope manages tokens in the web UI (Tokens): create
(the secret is shown once), list, revoke, history. The bootstrap token of a
new deployment has the scope. Tokens made before the scope existed don't, so
after upgrading such a deployment make the first one on the server:

```bash
docker compose exec server ngcdb token create -name alice -scopes admin -expires 2160h
```

That command is also the way back in: the UI and the API refuse to revoke the
last active admin token, but tokens expire and get lost.

### Limits per token

So that one runaway script, looping agent or stolen secret can't slow the
server for everyone, each token, and each signed-in person, has a request
rate, with a burst of one minute's worth. Past it the server answers 429 with
`Retry-After`. Host tokens (enrolment tokens and the ingest token each host
gets from enrolment) have their own, lower rate and a smaller body cap: an
agent makes a handful of requests every 10 minutes, and a host's snapshot is
well under 1 MiB.

| Variable | Default | What |
|---|---|---|
| `NGCDB_RATE_LIMIT` | 1200 | requests a minute per token or person; 0 is off |
| `NGCDB_HOST_RATE_LIMIT` | 30 | requests a minute per host token; 0 is off |
| `NGCDB_HOST_MAX_BODY` | 8 | MiB a host token may send in one request; 0 leaves the 32 MiB every request has |

The counts are kept in memory, per server process. A collector's ingest
token (`-ingest-scope cluster=…`) and write tokens get the general limit,
so a large cluster's snapshot still fits. If an Ansible play over many hosts
runs into 429s (each `cis` lookup is a request), raise `NGCDB_RATE_LIMIT`.

## Adding hosts

An administrator opens **Add a host** on the overview (`#/hosts/new`): it
makes an expiring enrolment token and shows what to paste on a Linux host (as
root, with systemd and curl) or a Windows host (PowerShell as administrator).
The commands fetch ngcdb-agent from this server, enrol the host and start the
agent as a service; the page lists the hosts as they enrol and report.
Running them again updates the agent and keeps the enrolment; a host enrolled
with another server (an old deployment) enrols again with this one. One
enrolled here under another URL needs its token revoked first. The token is
in the commands, so in that shell's history: it can only add hosts, expires,
and can be revoked on the page once the hosts are in.

A server rebuilt at the **same URL** (a reinstall, or a restore into a new
database) doesn't know its hosts' tokens, but their configs name its URL,
so the commands keep them and the agents are refused: `401 invalid token`
in their log (`journalctl -u ngcdb-agent`; it may first show up as a
warning about the network sweep, the first call that fails). Remove the
host's config (`/etc/ngcdb-agent/agent.json`, or
`%ProgramData%\ngcdb-agent\agent.json`) and run the commands again, or
run the Ansible role once with `-e ngcdb_agent_reenrol=true`
(ansible/README.md).

The image carries the agent builds, so they are always the server's version.
The server has to be reachable from the hosts at the address the page shows;
use `https://`, since the host runs what it
downloads as root. The Ansible role `ngcdb.cmdb.agent` does the same for many
hosts, from the server's builds, with the inventory plugin's groups
(ansible/README.md). Hosts reached in other ways (Windows over SSH with
PowerShell) get their connection variables from a config context, not
from host_vars (ansible/README.md, "Connection variables").

## Sign-in

People can sign in through Microsoft Entra ID (any OpenID Connect provider
works) instead of pasting a token. It is off unless all of
`NGCDB_OIDC_ISSUER` (`https://login.microsoftonline.com/<tenant id>/v2.0`),
`NGCDB_OIDC_CLIENT_ID`, `NGCDB_OIDC_CLIENT_SECRET` and `NGCDB_EXTERNAL_URL`
(the https origin people use, no path) are set; a partial set stops the server
at start. With it off, nothing changes. Optional: `NGCDB_SESSION_LENGTH`
(default `8h`).

In Entra: register an application (single tenant), add the web redirect URI
`https://<host>/auth/callback`, create a client secret, add the app roles
`reader`, `editor` and `admin` (for users and groups), and assign people to
them in Enterprise applications. No role means no access. A person's role is
read at sign-in and lasts for that session.

The provider is contacted when someone signs in, not at start, so an Entra
outage never stops the server or API tokens. Tokens keep working as before
(collectors, and the way back in).

With sign-in on, the sign-in page offers "Sign in with Microsoft" ("single
sign-on" for other providers) with the token form folded under it. The person
icon at the foot of the rail shows who you are, your role and when the session
ends. Signing out ends the ngcdb session, not the one with Microsoft. If it
doesn't work: "No access" means no app role is assigned; an error from the
provider about the redirect URI means `NGCDB_EXTERNAL_URL` and the registered
URI differ; "Sign-in is unavailable" means the server can't reach the issuer
(outbound HTTPS). The server's log has the reason for each.

### When someone leaves, or a role changes

Taking someone's role away in Entra stops their next sign-in, not a session
already open (up to `NGCDB_SESSION_LENGTH`). To end it now, as an
administrator open People:

- **Sign out everywhere** ends their sessions. They may sign in again, with
  the role Entra gives them then: use it when a role changed or a laptop was
  lost.
- **Disable** also refuses their next sign-in, whatever Entra says, until
  someone enables them. You can't disable yourself.

API tokens aren't tied to a person, so neither stops a token they hold. Their
entry on the People page links to the tokens they made; revoke what is theirs
under Tokens.

On the server, without signing in:

```bash
docker compose exec server ngcdb user list
```

```bash
docker compose exec server ngcdb user disable alice@example.com
```

`enable` and `sign-out` work the same way. Every change is in the audit log.

## Collectors

`collect-azure` and `collect-proxmox` are in the image and can run as
services of the same compose project, each behind a profile, so a small
deployment needs no cron and no other host. Each runs once at start, then
on a timer (`-every`; a failed run is tried again after a minute, then
doubling), and talks to the server over the compose network
(`http://server:8080`) like any collector. They stay separate programs, not
part of the server: a cloud credential is in the collector's container only,
and a slow or failing cloud API never touches the server. A larger
deployment can still run them on their own hosts from the release binaries.

1. Make a token for the collector: Collector on the Tokens page, with the
   source `azure` (for Proxmox, `proxmox,proxmox-backup`), or
   `docker compose exec server ngcdb token create -name collect-azure -scopes collect -source azure`.
   It can send what that collector sees and nothing else. Don't give a
   collector a read and write token: that one can also change the variables
   Ansible gets for every host.
2. Copy `collect-azure.env.example` (or `collect-proxmox.env.example`) to
   `collect-azure.env` beside `docker-compose.yml`, `chmod 600` it, and fill
   it in: the service principal (or the clusters and their token secrets)
   and the token.
3. Start it:

   ```bash
   docker compose --profile azure up -d
   ```

   Then add the profile to `.env` (`.env.example` has the line
   commented), so a plain `docker compose up -d`, and with it every
   upgrade, manages the collector too:

   ```
   COMPOSE_PROFILES=azure,proxmox
   ```

   Without it, compose leaves a profiled service alone: it keeps running,
   on the image it was started with. A `collect-proxmox` entry in
   `docker-compose.override.yml` (a CA mount, say) doesn't change that, as
   compose merges it with the service and its profile.
   `docker compose config --services` should list each collector you run.
4. Check it: `docker compose logs -f collect-azure` shows each run's counts,
   and the UI's Ingest runs page lists the runs. Runs are kept 14 days
   (`NGCDB_INGEST_RUN_RETENTION`, `0` keeps them forever); the newest run of
   each collector and scope stays, however old.

The interval is `COLLECT_AZURE_EVERY` (default `1h`) or
`COLLECT_PROXMOX_EVERY` (default `15m`) in `.env`. Other flags
(`-subscription`, `-app-settings`) and mounted files (a certificate, a
Proxmox CA) go in a `docker-compose.override.yml` beside the compose file:

```yaml
services:
  collect-azure:
    command: ["-every", "1h", "-subscription", "00000000-0000-0000-0000-000000000000"]
```

`command` in the override replaces the bundle's whole list, so repeat
`-every` in it. Two Azure flags need more than Reader, granted to the
collector's service principal first (cmd/collect-azure/README.md, which has
the commands):

| Flag | Adds | Needs |
|---|---|---|
| `-app-settings` | `depends_on` from each function app (and Logic App Standard) to its storage account, and to the Service Bus namespaces its settings name | `Microsoft.Web/sites/config/list/action` on the subscriptions, which reads **every** setting of every site: know what you grant |
| `-entra` | the tenant's own app registrations as `service_principal` CIs, with their credentials' expiry (never a value) | Microsoft Graph `Application.Read.All` (application permission, admin consent) |

```yaml
services:
  collect-azure:
    command: ["-every", "1h", "-app-settings", "-entra"]
```

Then `docker compose up -d collect-azure` runs it at once. A permission
missing fails the run, with the reason in its log, and loses nothing: a
subscription whose settings can't be read is sent as a delta (nothing goes
stale), and without Graph no tenant snapshot is sent. It is tried again
after a minute, then doubling.

The env files need Docker Compose 2.24 or later (`env_file` with
`required: false`).

### Networks

A collector reaches the server by the name `server`, which Docker resolves
only for containers on a network they share. The collector services are on
the project's `default` network, as the server and Postgres are in the
bundle's file. If your server is on other networks only (a proxy's network
and an internal one, say), add the internal one to each collector:

```yaml
services:
  collect-azure:
    networks: [ngcdb-internal]
```

Not the proxy's network: nothing routes to a collector, it only calls out.

### When it doesn't run

| What you see | Why | Fix |
|---|---|---|
| `service "collect-azure" has neither an image nor a build context specified` | `docker-compose.yml` predates the collectors (0.1.33 or earlier), so the override's `collect-azure` is the whole service | take `docker-compose.yml` from the release bundle |
| `dial tcp: lookup server on 127.0.0.11:53: server misbehaving` (or `no such host`) | the collector shares no network with the server | add the server's internal network to the collector ("Networks"), then `docker compose up -d collect-azure` |
| `unknown CI type "storage_account"` | the schema isn't applied yet | apply it on the Types page; the next try, within minutes, sends |
| `401` or `403` on `/api/ingest/azure` | `NGCDB_TOKEN` is missing, revoked or for another source | make a collector token for this source and put it in the collector's env file |
| `AADSTS7000215` / `AADSTS700016` | the client secret is wrong or expired, or the client ID is | fix `AZURE_CLIENT_SECRET` / `AZURE_CLIENT_ID` |
| `no subscriptions to collect` | the service principal has no role on any subscription | give it Reader (cmd/collect-azure/README.md) |

A failed run is tried again after a minute, then 2, 4 … up to the interval,
so after a fix, recreate the container (`docker compose up -d
collect-azure`) to run at once.

## Monitoring ngcdb

ngcdb reports on itself two ways; neither changes what it does.

- `GET /metrics`, always on and **unauthenticated**: Prometheus text
  (request latency by route, ingest runs and items by source, how long since
  each source's last good run, reported failures and storms, the database
  pool, the build). Anything that reaches the port reads it, so block it at
  the public proxy (above) and scrape the server's own port, for example
  from a Zabbix HTTP agent item (examples/zabbix/README.md, "Monitoring
  ngcdb itself"). It holds counts and names of sources, no CI data.
- OpenTelemetry over OTLP/gRPC, on when `OTEL_EXPORTER_OTLP_ENDPOINT` is set
  in `.env`: the same metrics, a trace per request (continuing a caller's
  `traceparent`) with a span for each SQL statement of 5 ms or more (or that
  failed) and a count of all of them, and the server's log lines,
  each with its trace ID. Zabbix 8 receives it on a proxy's APM collector;
  any OTLP collector works too.

| Variable | What |
|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | where to send, `http://host:4317` (plain) or `https://…`; per signal `OTEL_EXPORTER_OTLP_{TRACES,METRICS,LOGS}_ENDPOINT` |
| `OTEL_EXPORTER_OTLP_INSECURE`, `OTEL_EXPORTER_OTLP_CERTIFICATE` | TLS: `true` for plain gRPC, or a CA file inside the container |
| `OTEL_{TRACES,METRICS,LOGS}_EXPORTER` | `none` turns one signal off (only `otlp` and `none` are known) |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | `parentbased_traceidratio` and `0.1` keep one trace in ten; the default keeps every one |
| `OTEL_METRIC_EXPORT_INTERVAL` | milliseconds, default 60000 |
| `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES` | default `ngcdb`; add `deployment.environment.name=…` to tell servers apart |
| `OTEL_SDK_DISABLED` | `true` sends nothing |

Only gRPC is spoken (`OTEL_EXPORTER_OTLP_PROTOCOL` other than `grpc`
stops the server at start, as does an unknown exporter). An unreachable
collector never stops or slows the server: the export is retried and
logged as `telemetry export`. The server's start-up log line `telemetry`
says which signals it sends.

### Who asked what

The server logs a line per request (`docker compose logs server`), except
for `/healthz`, `/readyz` and `/metrics`:

```
msg=http method=PATCH path=/api/v1/cis status=200 dur_ms=12 actor=user:alex remote=172.18.0.1 forwarded_for=192.0.2.10
```

| Field | What |
|---|---|
| `actor` | who asked, as the audit log names them: `user:<handle>` or `token:<name>`. Left out when the request had no credentials, or bad ones |
| `remote` | the address the connection came from: the proxy's, if you have one |
| `forwarded_for` | the client's address according to that proxy (the last one in `X-Forwarded-For`). The nginx example above and Traefik send it |

Trust `forwarded_for` only on lines whose `remote` is your proxy: a client
that reaches the server's own port can send any value. Behind two proxies
it is the address of the outer one.

Docker deletes a container's log with the container, so an upgrade starts
an empty one. To look further back, send the log elsewhere: a Docker
logging driver such as `journald`, or the OpenTelemetry export above. It
holds names and addresses of people, so keep it only as long as you need.

## Checklist for a new deployment

- [ ] `.env` is 0600, never committed, and its secrets are in your password
      store too.
- [ ] TLS proxy in front, port bound to loopback.
- [ ] `/metrics` blocked at the proxy, and scraped (or OTLP sent) by your
      monitoring.
- [ ] Nightly backup running, and the backup directory copied off the host.
- [ ] One restore tried.
- [ ] A personal token per person, with an expiry (the Tokens page, or
      `ngcdb token create`), the bootstrap `admin` token kept for
      emergencies only.
- [ ] Agents enrolled over `https://` with an expiring enrolment token.
- [ ] Each collector has its own write token, and its env file is 0600.
- [ ] Each collector's profile is in `COMPOSE_PROFILES` in `.env`
      (`docker compose config --services` lists it).
