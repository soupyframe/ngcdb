-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Core tables for ngcdb. gen_random_uuid() is built in
-- from PostgreSQL 13, so no extension is needed.

-- CI types are data: the attribute JSON Schema is stored, not compiled in.
CREATE TABLE ci_type (
    name             text PRIMARY KEY CHECK (name ~ '^[a-z][a-z0-9_]{0,62}$'),
    display_name     text NOT NULL DEFAULT '',
    description      text NOT NULL DEFAULT '',
    attribute_schema jsonb NOT NULL DEFAULT '{"type": "object"}',
    -- Ordered identification keys used by ingest. The pseudo-key
    -- "name" matches ci.name.
    identity_keys    text[] NOT NULL DEFAULT '{}',
    version          integer NOT NULL DEFAULT 1,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE ci (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    type       text NOT NULL REFERENCES ci_type (name) ON DELETE RESTRICT,
    name       text NOT NULL CHECK (name <> ''),
    status     text NOT NULL DEFAULT 'active'
               CHECK (status IN ('planned', 'active', 'stale', 'retired')),
    owner      text NOT NULL DEFAULT '',
    tags       text[] NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ci_type_name_idx ON ci (type, name);
CREATE INDEX ci_tags_idx ON ci USING gin (tags);

-- One row per (CI, key, kind, source): several sources may observe the same
-- key, and intended vs observed is what drift detection compares.
CREATE TABLE ci_attribute_value (
    ci_id      uuid NOT NULL REFERENCES ci (id) ON DELETE CASCADE,
    key        text NOT NULL CHECK (key <> ''),
    kind       text NOT NULL CHECK (kind IN ('intended', 'observed')),
    source     text NOT NULL CHECK (source <> ''),
    value      jsonb NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (ci_id, key, kind, source)
);
-- Identity lookups during ingest: key = $1 AND value = $2.
CREATE INDEX ci_attribute_value_key_value_idx ON ci_attribute_value (key, value);

CREATE TABLE relationship_type (
    name              text PRIMARY KEY CHECK (name ~ '^[a-z][a-z0-9_]{0,62}$'),
    inverse_name      text NOT NULL CHECK (inverse_name ~ '^[a-z][a-z0-9_]{0,62}$'),
    description       text NOT NULL DEFAULT '',
    -- Allowed CI types at each end; empty means any type.
    from_types        text[] NOT NULL DEFAULT '{}',
    to_types          text[] NOT NULL DEFAULT '{}',
    cardinality       text NOT NULL DEFAULT 'many_to_many'
                      CHECK (cardinality IN ('one_to_one', 'one_to_many', 'many_to_one', 'many_to_many')),
    layer             text NOT NULL DEFAULT 'application'
                      CHECK (layer IN ('physical', 'virtual', 'network', 'application', 'service', 'business')),
    -- Impact rule: which way failure propagates along the edge, and how.
    impact_direction  text NOT NULL DEFAULT 'none'
                      CHECK (impact_direction IN ('none', 'to_from', 'from_to', 'both')),
    impact_mode       text NOT NULL DEFAULT 'full'
                      CHECK (impact_mode IN ('full', 'degraded', 'none')),
    attribute_schema  jsonb NOT NULL DEFAULT '{"type": "object"}',
    version           integer NOT NULL DEFAULT 1,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE relationship (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    type        text NOT NULL REFERENCES relationship_type (name) ON DELETE RESTRICT,
    from_ci     uuid NOT NULL REFERENCES ci (id) ON DELETE CASCADE,
    to_ci       uuid NOT NULL REFERENCES ci (id) ON DELETE CASCADE,
    kind        text NOT NULL CHECK (kind IN ('intended', 'observed')),
    source      text NOT NULL CHECK (source <> ''),
    attributes  jsonb NOT NULL DEFAULT '{}',
    confidence  real CHECK (confidence IS NULL OR (confidence >= 0 AND confidence <= 1)),
    first_seen  timestamptz NOT NULL DEFAULT now(),
    last_seen   timestamptz NOT NULL DEFAULT now(),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    CHECK (from_ci <> to_ci),
    UNIQUE (type, from_ci, to_ci, kind, source)
);
CREATE INDEX relationship_from_idx ON relationship (from_ci, type);
CREATE INDEX relationship_to_idx ON relationship (to_ci, type);

-- Append-only audit log with field-level diffs. ci_ids lists every
-- CI the change touches (both ends of a relationship), for per-CI history.
CREATE TABLE change_log (
    id        bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    at        timestamptz NOT NULL DEFAULT clock_timestamp(),
    actor     text NOT NULL,
    source    text NOT NULL,
    entity    text NOT NULL
              CHECK (entity IN ('ci_type', 'relationship_type', 'ci', 'relationship', 'config_context', 'api_token')),
    entity_id text NOT NULL,
    op        text NOT NULL CHECK (op IN ('create', 'update', 'delete')),
    ci_ids    uuid[] NOT NULL DEFAULT '{}',
    diff      jsonb NOT NULL DEFAULT '[]'
);
CREATE INDEX change_log_ci_ids_idx ON change_log USING gin (ci_ids);
CREATE INDEX change_log_entity_idx ON change_log (entity, entity_id, id);

CREATE FUNCTION change_log_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'change_log is append-only';
END;
$$;
CREATE TRIGGER change_log_no_update_delete
    BEFORE UPDATE OR DELETE ON change_log
    FOR EACH ROW EXECUTE FUNCTION change_log_append_only();
CREATE TRIGGER change_log_no_truncate
    BEFORE TRUNCATE ON change_log
    FOR EACH STATEMENT EXECUTE FUNCTION change_log_append_only();

-- Config inheritance: deep-merged broad → specific, then by weight.
CREATE TABLE config_context (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name        text NOT NULL UNIQUE CHECK (name <> ''),
    description text NOT NULL DEFAULT '',
    scope_kind  text NOT NULL
                CHECK (scope_kind IN ('global', 'environment', 'site', 'role', 'tag', 'ci')),
    scope_value text NOT NULL DEFAULT '',
    weight      integer NOT NULL DEFAULT 0,
    data        jsonb NOT NULL DEFAULT '{}',
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    CHECK ((scope_kind = 'global') = (scope_value = ''))
);
CREATE INDEX config_context_scope_idx ON config_context (scope_kind, scope_value);

-- API tokens: only the SHA-256 of the token is stored.
CREATE TABLE api_token (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name         text NOT NULL UNIQUE CHECK (name <> ''),
    token_hash   bytea NOT NULL UNIQUE,
    scopes       text[] NOT NULL DEFAULT '{read,write}',
    created_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz,
    revoked_at   timestamptz,
    last_used_at timestamptz
);

-- Ingest observability.
CREATE TABLE ingest_run (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    source      text NOT NULL,
    mode        text NOT NULL CHECK (mode IN ('snapshot', 'delta')),
    scope_key   text NOT NULL,
    scope       jsonb NOT NULL DEFAULT '{}',
    started_at  timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    counts      jsonb NOT NULL DEFAULT '{}',
    errors      jsonb NOT NULL DEFAULT '[]'
);
CREATE INDEX ingest_run_source_idx ON ingest_run (source, started_at DESC);

-- Which CIs a (source, scope) snapshot has reported, for stale detection.
CREATE TABLE ingest_presence (
    source      text NOT NULL,
    scope_key   text NOT NULL,
    ci_id       uuid NOT NULL REFERENCES ci (id) ON DELETE CASCADE,
    last_run_id uuid NOT NULL REFERENCES ingest_run (id),
    last_seen   timestamptz NOT NULL DEFAULT now(),
    missed_runs integer NOT NULL DEFAULT 0,
    PRIMARY KEY (source, scope_key, ci_id)
);
