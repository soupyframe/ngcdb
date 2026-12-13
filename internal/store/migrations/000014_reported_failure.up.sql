-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Reported failures: what a monitoring system currently says
-- is down, held only as context for impact answers. Not CI data: no
-- change_log rows, no effect on CI status, and no history. A row is
-- deleted when its NMS reports it up, leaves it out of a resync, or stops
-- refreshing it past expires_at (expired rows are ignored, then purged by
-- the next report).
CREATE TABLE reported_failure (
    source       text        NOT NULL,
    ci_id        uuid        NOT NULL REFERENCES ci (id),
    ref          text        NOT NULL DEFAULT '', -- the NMS's own reference (an event ID); '' when none
    reported_at  timestamptz NOT NULL DEFAULT now(),
    refreshed_at timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    PRIMARY KEY (source, ci_id, ref)
);
CREATE INDEX reported_failure_expires_at ON reported_failure (expires_at);

-- report: a token for a monitoring system, which may report failures for
-- one source (ingest_source) and ask for impact, nothing else.
ALTER TABLE api_token DROP CONSTRAINT api_token_grant_check;
ALTER TABLE api_token ADD CONSTRAINT api_token_grant_check CHECK (
    (scopes <@ '{read,write}' AND ingest_source IS NULL AND ingest_scope IS NULL AND ingest_types IS NULL)
 OR (scopes = '{ingest}' AND ingest_source IS NOT NULL AND jsonb_typeof(ingest_scope) = 'object'
     AND ingest_scope <> '{}' AND cardinality(ingest_types) > 0)
 OR (scopes = '{enrol}' AND ingest_source IS NOT NULL AND ingest_scope IS NULL
     AND cardinality(ingest_types) > 0)
 OR (scopes = '{report}' AND ingest_source IS NOT NULL AND ingest_scope IS NULL AND ingest_types IS NULL)
);
