# Cutting a release

A release is a signed tag on `master`; the release workflow
(`.github/workflows/release.yml`) does the rest: tests, the image, the
binaries, the signatures and the GitHub release
([deploy.md](deploy.md), "What a release is"). Anyone who can push tags
can cut one. It takes about half an hour, most of it waiting.

Versions follow [semantic versioning](https://semver.org/): from 1.0, a
minor release only adds (see [api-contract.md](api-contract.md) and the
promise at the top of [CHANGELOG.md](../CHANGELOG.md)); anything breaking
waits for 2.0, deprecated for a minor release first. A patch release only
fixes.

## Before the tag

1. **`master` is green**: CI and the security checks passed on its last
   commit, and no Dependabot alert is open that a release should carry.

2. **The benchmark passes** (needs Docker, some minutes):

   ```bash
   scripts/bench.sh
   ```

   It fails if a target is missed. Keep its table for the notes when
   something changed the numbers.

3. **The changelog has the release.** Rename `## Unreleased` to
   `## X.Y.Z (YYYY-MM-DD)` and add an empty `## Unreleased` above it. Check
   it says what an upgrade needs:
   - `Upgrade: migration N` for every migration added since the last
     release (`git diff --name-only vLAST -- internal/store/migrations`);
   - `apply the schema pack` if `schema-packs/` changed;
   - anything deprecated, under **Deprecated**, and any setting renamed or
     added that someone must set.

   `scripts/changelog.sh vX.Y.Z` prints what the release's notes will be;
   the workflow stops if it prints nothing. Merge the change as a PR.

4. **Try it** when the release has migrations or changes the install:
   build the image from `master` and upgrade a copy of a real deployment
   (restore last night's backup on a spare host, [deploy.md](deploy.md),
   "Backups and restore").

## The tag

```bash
git switch master && git pull
```

```bash
git tag -s vX.Y.Z -m "ngcdb vX.Y.Z"
```

```bash
git push origin vX.Y.Z
```

A tag with a suffix (`v1.1.0-rc.1`) is a pre-release: its image gets only
its own tag, never `latest`, and its notes are its version's section or,
until that exists, `Unreleased`.

## After the tag

1. The workflow's three jobs (test, image, binaries) pass:
   `gh run watch` or the Actions tab. If one fails, fix it on `master`
   and release again under the same version: delete the GitHub release if
   it was made (`gh release delete vX.Y.Z`), then the tag
   (`git push origin :vX.Y.Z` and `git tag -d vX.Y.Z`), and tag again. An
   image already pushed for X.Y.Z is replaced by the new one. Once anyone
   may have installed it, don't reuse the version: fix forward with the
   next patch release.
2. Check what was published, as a user would ([deploy.md](deploy.md),
   "Checking a release"): `cosign verify` the image and `SHA256SUMS`.
3. Upgrade a deployment ([deploy.md](deploy.md), "Upgrade") and check
   `docker compose exec server ngcdb version`.

## When something goes wrong in production

[deploy.md](deploy.md) holds what an operator needs: "Monitoring ngcdb"
(`/metrics`, traces with every slow SQL statement, the log), "When it
doesn't run" for collectors, "Rolling back an upgrade", and the ingest
runs page, which keeps each collector's last run and its errors. Every
change any person, token or collector made is in the audit log.
