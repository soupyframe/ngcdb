-- SPDX-License-Identifier: AGPL-3.0-only
--
-- change_log is append-only, so policy entries written meanwhile stay; the
-- narrower check applies to new rows only (NOT VALID).

ALTER TABLE change_log DROP CONSTRAINT change_log_entity_check;
ALTER TABLE change_log ADD CONSTRAINT change_log_entity_check
    CHECK (entity IN ('ci_type', 'relationship_type', 'ci', 'relationship', 'config_context', 'api_token',
                      'vlan', 'ip_prefix', 'ip_address'))
    NOT VALID;

DROP TABLE policy;
