-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Network sweep: addresses a scanner saw responding in the
-- prefixes flagged for scanning. Not CI data: no change_log rows for
-- sightings (a person deleting one is logged), first and last seen only.
-- An address seen here is never handed out by "allocate next free".
-- methods says how it was seen (icmp, arp; more later), never an enum, so
-- new probes need no migration.
ALTER TABLE ip_prefix ADD COLUMN scan boolean NOT NULL DEFAULT false;
-- The host whose ngcdb-agent scans the prefix (none: a scan token does).
ALTER TABLE ip_prefix ADD COLUMN scanner_ci uuid REFERENCES ci (id) ON DELETE RESTRICT,
    ADD CONSTRAINT ip_prefix_scanner_check CHECK (scanner_ci IS NULL OR scan);
-- When a scanner last reported the prefix (any source); not in change_log.
ALTER TABLE ip_prefix ADD COLUMN scanned_at timestamptz;

CREATE TABLE seen_address (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    address    inet NOT NULL
               CHECK (masklen(address) = CASE family(address) WHEN 4 THEN 32 ELSE 128 END),
    source     text NOT NULL,
    methods    text[] NOT NULL CHECK (cardinality(methods) > 0),
    first_seen timestamptz NOT NULL DEFAULT now(),
    last_seen  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (address, source)
);
CREATE INDEX seen_address_address_idx ON seen_address USING gist (address inet_ops);

ALTER TABLE api_token DROP CONSTRAINT api_token_grant_check;
ALTER TABLE api_token ADD CONSTRAINT api_token_grant_check CHECK (
    (scopes <@ '{read,write}' AND ingest_source IS NULL AND ingest_scope IS NULL AND ingest_types IS NULL)
 OR (scopes = '{read,write,admin}' AND ingest_source IS NULL AND ingest_scope IS NULL AND ingest_types IS NULL)
 OR (scopes = '{ingest}' AND ingest_source IS NOT NULL AND jsonb_typeof(ingest_scope) = 'object'
     AND ingest_scope <> '{}' AND cardinality(ingest_types) > 0)
 OR (scopes = '{enrol}' AND ingest_source IS NOT NULL AND ingest_scope IS NULL
     AND cardinality(ingest_types) > 0)
 OR (scopes IN ('{report}', '{scan}') AND ingest_source IS NOT NULL AND ingest_scope IS NULL AND ingest_types IS NULL)
);

ALTER TABLE change_log DROP CONSTRAINT change_log_entity_check;
ALTER TABLE change_log ADD CONSTRAINT change_log_entity_check
    CHECK (entity IN ('ci_type', 'relationship_type', 'ci', 'relationship', 'config_context', 'api_token',
                      'vlan', 'ip_prefix', 'ip_address', 'policy', 'app_user', 'session', 'known_error',
                      'dismissal', 'seen_address'));
