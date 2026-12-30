-- SPDX-License-Identifier: AGPL-3.0-only

-- An older server doesn't know the scope, so its tokens go; change_log keeps
-- their history.
DELETE FROM api_token WHERE scopes = '{collect}';
ALTER TABLE api_token DROP COLUMN ingest_more_sources;
ALTER TABLE api_token DROP CONSTRAINT api_token_grant_check;
ALTER TABLE api_token ADD CONSTRAINT api_token_grant_check CHECK (
    (scopes <@ '{read,write}' AND ingest_source IS NULL AND ingest_scope IS NULL AND ingest_types IS NULL)
 OR (scopes = '{read,write,admin}' AND ingest_source IS NULL AND ingest_scope IS NULL AND ingest_types IS NULL)
 OR (scopes = '{ingest}' AND ingest_source IS NOT NULL AND jsonb_typeof(ingest_scope) = 'object'
     AND ingest_scope <> '{}' AND cardinality(ingest_types) > 0)
 OR (scopes = '{enrol}' AND ingest_source IS NOT NULL AND ingest_scope IS NULL
     AND cardinality(ingest_types) > 0)
 OR (scopes IN ('{report}', '{scan}') AND ingest_source IS NOT NULL AND ingest_scope IS NULL AND ingest_types IS NULL)
);
