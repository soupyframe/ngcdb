-- SPDX-License-Identifier: AGPL-3.0-only

-- Change requests: a record of work on production and why,
-- the CIs it touches with the outage each expects, and its lifecycle
-- (draft, submitted, approved or rejected, in progress, succeeded or
-- failed, or cancelled). A typed table, not CIs; never deleted, every
-- write in change_log.
CREATE TABLE change_request (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    number        bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
    title         text NOT NULL CHECK (title <> ''),
    status        text NOT NULL DEFAULT 'draft'
                  CHECK (status IN ('draft', 'submitted', 'approved', 'rejected', 'in_progress', 'succeeded', 'failed', 'cancelled')),
    description   text NOT NULL DEFAULT '',
    requester     text NOT NULL DEFAULT '',
    implementer   text NOT NULL DEFAULT '',
    manager       text NOT NULL DEFAULT '',
    risk          text NOT NULL DEFAULT 'low' CHECK (risk IN ('low', 'medium', 'high')),
    impact        text NOT NULL DEFAULT 'low' CHECK (impact IN ('low', 'medium', 'high')),
    backout_plan  text NOT NULL DEFAULT '',
    planned_start timestamptz,
    planned_end   timestamptz,
    decided_by    text NOT NULL DEFAULT '',
    decided_at    timestamptz,
    decision_note text NOT NULL DEFAULT '',
    started_at    timestamptz,
    ended_at      timestamptz,
    outcome       text NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    CHECK (planned_end IS NULL OR planned_start IS NULL OR planned_end > planned_start)
);
CREATE INDEX change_request_status ON change_request (status);

-- The CIs a change request touches, each with the outage it expects.
CREATE TABLE change_request_ci (
    change_request_id uuid NOT NULL REFERENCES change_request (id),
    ci_id             uuid NOT NULL REFERENCES ci (id),
    outage            text NOT NULL CHECK (outage IN ('none', 'degraded', 'outage')),
    PRIMARY KEY (change_request_id, ci_id)
);
CREATE INDEX change_request_ci_ci ON change_request_ci (ci_id);

ALTER TABLE change_log DROP CONSTRAINT change_log_entity_check;
ALTER TABLE change_log ADD CONSTRAINT change_log_entity_check
    CHECK (entity IN ('ci_type', 'relationship_type', 'ci', 'relationship', 'config_context', 'api_token',
                      'vlan', 'ip_prefix', 'ip_address', 'policy', 'app_user', 'session', 'known_error',
                      'dismissal', 'seen_address', 'ip_range', 'change_request'));
