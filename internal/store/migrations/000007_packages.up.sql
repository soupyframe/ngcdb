-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Package inventory: a typed high-volume table, not CIs.
-- software_package is the deduplicated catalogue; a row is never deleted.
-- host_package says which source reports which package on which CI. An
-- ingest item's package list replaces that source's rows for the CI; each
-- change is one change_log entry on the CI listing what was added and
-- removed, so the history of a host's packages is in change_log.

CREATE TABLE software_package (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name       text NOT NULL CHECK (name <> ''),
    version    text NOT NULL CHECK (version <> ''),
    arch       text NOT NULL DEFAULT '',
    repo       text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (name, version, arch, repo)
);

CREATE TABLE host_package (
    ci_id      uuid NOT NULL REFERENCES ci (id) ON DELETE CASCADE,
    source     text NOT NULL CHECK (source <> ''),
    package_id bigint NOT NULL REFERENCES software_package (id),
    first_seen timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (ci_id, source, package_id)
);
-- "Which hosts have package X": by package.
CREATE INDEX host_package_package_idx ON host_package (package_id);
