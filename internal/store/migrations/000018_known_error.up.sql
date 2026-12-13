-- SPDX-License-Identifier: AGPL-3.0-only

-- Known errors: a problem whose cause, workaround or solution
-- is known, and the CIs it affects; together a knowledge base. A typed table, not CIs; never
-- deleted (retired instead), every write in change_log.
CREATE TABLE known_error (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    number      bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
    title       text NOT NULL CHECK (title <> ''),
    status      text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'workaround', 'fixed', 'retired')),
    symptoms    text NOT NULL DEFAULT '',
    cause       text NOT NULL DEFAULT '',
    workaround  text NOT NULL DEFAULT '',
    solution    text NOT NULL DEFAULT '',
    problem_ref text NOT NULL DEFAULT '',
    fix_ref     text NOT NULL DEFAULT '',
    ci_ids      uuid[] NOT NULL DEFAULT '{}',
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX known_error_ci_ids ON known_error USING gin (ci_ids);
CREATE INDEX known_error_status ON known_error (status);

ALTER TABLE change_log DROP CONSTRAINT change_log_entity_check;
ALTER TABLE change_log ADD CONSTRAINT change_log_entity_check
    CHECK (entity IN ('ci_type', 'relationship_type', 'ci', 'relationship', 'config_context', 'api_token',
                      'vlan', 'ip_prefix', 'ip_address', 'policy', 'app_user', 'session', 'known_error'));
