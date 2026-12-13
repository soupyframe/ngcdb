# Contributing to ngcdb

Thanks for helping. ngcdb is AGPL-3.0-only, except the `ingest` and `impact`
packages, which are Apache-2.0. Contributions need a signed
[Contributor Licence Agreement](CLA.md): you keep the copyright in your work
and give the maintainer a licence to it, so ngcdb can also be offered under
other terms. A bot asks you to sign on your first pull request; once covers
every later one. This file lists the conventions every change follows and
what a pull request needs.

## Before you start

- The design as built is in [docs/](docs/) and the package READMEs. For
  anything larger than a fix, open an issue first so the design and scope
  can be agreed before the code.
- Adding a CI type, attribute, relationship type or config context? Follow
  [docs/modelling.md](docs/modelling.md) and its pull request checklist.

## Rules every change follows

- **No company material.** No real hostnames, IPs, domains, exports,
  internal schema or credentials anywhere: code, tests, fixtures, docs or
  commit messages. Use `example.com` / `example.local`, the RFC 5737
  documentation ranges (`192.0.2.0/24`, `198.51.100.0/24`,
  `203.0.113.0/24`) and obviously fake names (`hv-01`, `app01`).
- **A new CI type or field never needs a code change.** If a feature seems
  to need type-specific Go code, express it as schema data instead (a JSON
  Schema keyword, an `x-ngcdb-*` extension or a column on `ci_type`).
- **Nothing is hard-deleted from the CI store,** and every write goes to
  `change_log` in the same transaction.
- **Licence headers.** Every Go file starts with
  `// SPDX-License-Identifier: AGPL-3.0-only` on line 1, then a blank line
  (`Apache-2.0` under `ingest/` and `impact/`). SQL, YAML, shell, Python
  and TypeScript files carry the same header as a comment.
- Files are UTF-8 with LF line endings.
- **Dependencies.** Prefer the standard library. A new dependency needs a
  reason in the commit message.

## Checks

All of these must pass before a pull request is merged (CI runs them too):

```sh
gofmt -l .                              # must print nothing
go vet ./...
go vet -tags=integration ./...
go test ./...                           # unit tests, no Docker needed
go test -tags=integration ./...         # needs Docker
```

Unit tests sit next to the code and must pass without Docker. Anything that
needs PostgreSQL goes in a `*_integration_test.go` file with
`//go:build integration` and uses `storetest.New(t)`. On Docker Desktop for
Windows, set `TESTCONTAINERS_RYUK_DISABLED=true`.

The Ansible collection has its own tests:
`cd ansible && python -m pytest tests/unit` (on Linux, WSL or in a
container, since ansible-core does not run on native Windows).

CI also checks for known vulnerabilities (`.github/workflows/security.yml`,
on every pull request and weekly): `govulncheck`, `npm audit` over the web
UI's runtime dependencies, and Grype over the server image. Dependabot
(`.github/dependabot.yml`) proposes dependency updates weekly; an npm update
that changes the built UI needs `npm run build` in `web/` and the rebuilt
`ui/react` committed on its branch.

## Commits and pull requests

- Work on a branch and open a pull request against `master`; never push to
  `master` directly and never force-push a shared branch.
- Keep commits small, each with a message that says why.
- A change to the ingest wire types also changes `ingest/schema/` and its
  examples; the `ingest` package stays standard-library only and only gains
  fields, since other repositories import it.
