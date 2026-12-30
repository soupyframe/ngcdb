-- SPDX-License-Identifier: AGPL-3.0-only

-- Tokens for collectors: scope collect, a token's only scope, may send one
-- source's items for any ingest scope (every cluster or subscription it
-- reads) and that source's managed prefixes, and nothing else. A collector
-- that sends several sources lists the others in ingest_more_sources. Item
-- types are optional: none means every type.
ALTER TABLE api_token ADD COLUMN ingest_more_sources text[]
    CHECK (ingest_more_sources IS NULL OR (scopes = '{collect}' AND cardinality(ingest_more_sources) > 0));
ALTER TABLE api_token DROP CONSTRAINT api_token_grant_check;
ALTER TABLE api_token ADD CONSTRAINT api_token_grant_check CHECK (
    (scopes <@ '{read,write}' AND ingest_source IS NULL AND ingest_scope IS NULL AND ingest_types IS NULL)
 OR (scopes = '{read,write,admin}' AND ingest_source IS NULL AND ingest_scope IS NULL AND ingest_types IS NULL)
 OR (scopes = '{ingest}' AND ingest_source IS NOT NULL AND jsonb_typeof(ingest_scope) = 'object'
     AND ingest_scope <> '{}' AND cardinality(ingest_types) > 0)
 OR (scopes = '{enrol}' AND ingest_source IS NOT NULL AND ingest_scope IS NULL
     AND cardinality(ingest_types) > 0)
 OR (scopes = '{collect}' AND ingest_source IS NOT NULL AND ingest_scope IS NULL
     AND (ingest_types IS NULL OR cardinality(ingest_types) > 0))
 OR (scopes IN ('{report}', '{scan}') AND ingest_source IS NOT NULL AND ingest_scope IS NULL AND ingest_types IS NULL)
);
