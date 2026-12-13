-- SPDX-License-Identifier: AGPL-3.0-only
--
-- change_log is append-only, so IPAM entries written meanwhile stay; the
-- narrower check applies to new rows only (NOT VALID).

ALTER TABLE change_log DROP CONSTRAINT change_log_entity_check;
ALTER TABLE change_log ADD CONSTRAINT change_log_entity_check
    CHECK (entity IN ('ci_type', 'relationship_type', 'ci', 'relationship', 'config_context', 'api_token'))
    NOT VALID;

DROP TABLE ip_address;
DROP TABLE ip_prefix;
DROP TABLE vlan;
