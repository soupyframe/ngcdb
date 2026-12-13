-- SPDX-License-Identifier: AGPL-3.0-only

-- Scan tokens are revoked by removing them; change_log is append-only, so
-- its seen_address rows stay: the constraint skips checking them.
DELETE FROM api_token WHERE scopes = '{scan}';
ALTER TABLE api_token DROP CONSTRAINT api_token_grant_check;
ALTER TABLE api_token ADD CONSTRAINT api_token_grant_check CHECK (
    (scopes <@ '{read,write}' AND ingest_source IS NULL AND ingest_scope IS NULL AND ingest_types IS NULL)
 OR (scopes = '{read,write,admin}' AND ingest_source IS NULL AND ingest_scope IS NULL AND ingest_types IS NULL)
 OR (scopes = '{ingest}' AND ingest_source IS NOT NULL AND jsonb_typeof(ingest_scope) = 'object'
     AND ingest_scope <> '{}' AND cardinality(ingest_types) > 0)
 OR (scopes = '{enrol}' AND ingest_source IS NOT NULL AND ingest_scope IS NULL
     AND cardinality(ingest_types) > 0)
 OR (scopes = '{report}' AND ingest_source IS NOT NULL AND ingest_scope IS NULL AND ingest_types IS NULL)
);
ALTER TABLE change_log DROP CONSTRAINT change_log_entity_check;
ALTER TABLE change_log ADD CONSTRAINT change_log_entity_check
    CHECK (entity IN ('ci_type', 'relationship_type', 'ci', 'relationship', 'config_context', 'api_token',
                      'vlan', 'ip_prefix', 'ip_address', 'policy', 'app_user', 'session', 'known_error',
                      'dismissal'))
    NOT VALID;
DROP TABLE seen_address;
ALTER TABLE ip_prefix DROP COLUMN scanned_at;
ALTER TABLE ip_prefix DROP COLUMN scanner_ci;
ALTER TABLE ip_prefix DROP COLUMN scan;
