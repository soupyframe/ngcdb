-- SPDX-License-Identifier: AGPL-3.0-only

-- Dismissals: what a person decided a review queue should stop proposing
-- (a host's service that is no component, say). One row per (queue, key);
-- the key is the queue's own. Taken back by deleting the row; every write
-- is in change_log (entity dismissal), so the decision stays on record.
CREATE TABLE dismissal (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    queue      text NOT NULL CHECK (queue ~ '^[a-z][a-z0-9_]{0,62}$'),
    key        text NOT NULL CHECK (key <> '' AND length(key) <= 1024),
    note       text NOT NULL DEFAULT '',
    ci_id      uuid REFERENCES ci (id),
    actor      text NOT NULL,
    source     text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (queue, key)
);

ALTER TABLE change_log DROP CONSTRAINT change_log_entity_check;
ALTER TABLE change_log ADD CONSTRAINT change_log_entity_check
    CHECK (entity IN ('ci_type', 'relationship_type', 'ci', 'relationship', 'config_context', 'api_token',
                      'vlan', 'ip_prefix', 'ip_address', 'policy', 'app_user', 'session', 'known_error',
                      'dismissal'));
