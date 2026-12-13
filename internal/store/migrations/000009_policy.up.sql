-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Compliance policies: rules as data. A policy picks the CIs
-- it covers (type, statuses, selector filters) and the filters each must
-- satisfy (require), in the attribute filter language of GET /api/cis. The
-- server evaluates them on request; every change is in change_log.

CREATE TABLE policy (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name        text NOT NULL UNIQUE CHECK (name ~ '^[a-z0-9][a-z0-9_.-]{0,127}$'),
    description text NOT NULL DEFAULT '',
    ci_type     text NOT NULL DEFAULT '',
    statuses    text[] NOT NULL DEFAULT '{}',
    selector    text[] NOT NULL DEFAULT '{}',
    require     text[] NOT NULL CHECK (cardinality(require) > 0),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE change_log DROP CONSTRAINT change_log_entity_check;
ALTER TABLE change_log ADD CONSTRAINT change_log_entity_check
    CHECK (entity IN ('ci_type', 'relationship_type', 'ci', 'relationship', 'config_context', 'api_token',
                      'vlan', 'ip_prefix', 'ip_address', 'policy'));
