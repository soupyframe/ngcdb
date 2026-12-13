-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Sign-in through an OpenID Connect provider: the people who
-- signed in, and their browser sessions.

-- A person, keyed by what the provider says is stable: (issuer, subject), where
-- subject is the Entra object ID when the token has tid and oid, else sub.
-- Names and emails change, so they are only labels. handle is how the person
-- appears in change_log (actor "user:<handle>"): unique, fixed at first
-- sign-in, and limited to characters that cannot imitate another actor.
CREATE TABLE app_user (
    id             uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    issuer         text        NOT NULL,
    subject        text        NOT NULL,
    tenant_id      text,
    object_id      text,
    handle         text        NOT NULL CHECK (handle ~ '^[A-Za-z0-9._@+-]{1,64}$'),
    display_name   text        NOT NULL DEFAULT '',
    email          text        NOT NULL DEFAULT '',
    disabled       boolean     NOT NULL DEFAULT false,
    last_sign_in_at timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (issuer, subject)
);
CREATE UNIQUE INDEX app_user_handle ON app_user (lower(handle));

-- A browser session. Only the SHA-256 of the cookie's secret is stored. scopes
-- are fixed at sign-in from the provider's app role.
CREATE TABLE session (
    id         uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    token_hash bytea       NOT NULL UNIQUE,
    user_id    uuid        NOT NULL REFERENCES app_user (id),
    scopes     text[]      NOT NULL CHECK (scopes IN ('{read}', '{read,write}', '{read,write,admin}')),
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz
);
CREATE INDEX session_by_user ON session (user_id);
CREATE INDEX session_expires_at ON session (expires_at);

ALTER TABLE change_log DROP CONSTRAINT change_log_entity_check;
ALTER TABLE change_log ADD CONSTRAINT change_log_entity_check
    CHECK (entity IN ('ci_type', 'relationship_type', 'ci', 'relationship', 'config_context', 'api_token',
                      'vlan', 'ip_prefix', 'ip_address', 'policy', 'app_user', 'session'));
