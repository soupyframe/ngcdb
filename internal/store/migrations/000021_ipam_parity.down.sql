-- SPDX-License-Identifier: AGPL-3.0-only

-- change_log is append-only, so its ip_range rows stay: the constraint
-- skips checking them.
ALTER TABLE change_log DROP CONSTRAINT change_log_entity_check;
ALTER TABLE change_log ADD CONSTRAINT change_log_entity_check
    CHECK (entity IN ('ci_type', 'relationship_type', 'ci', 'relationship', 'config_context', 'api_token',
                      'vlan', 'ip_prefix', 'ip_address', 'policy', 'app_user', 'session', 'known_error',
                      'dismissal', 'seen_address'))
    NOT VALID;
DROP TABLE ip_range;
ALTER TABLE ip_prefix DROP COLUMN gateway;
ALTER TABLE ip_prefix DROP COLUMN owner;
ALTER TABLE ip_prefix DROP COLUMN name;
