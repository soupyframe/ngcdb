-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Ingest and enrolment tokens. A token on every host must not
-- be able to rewrite the CMDB, so besides read and write there are two
-- narrow scopes, each a token's only scope:
--   ingest: POST /api/ingest/{ingest_source} only, with exactly ingest_scope
--           as the request scope and items of ingest_types only;
--   enrol:  POST /api/enrol only, which creates an ingest token for one host
--           (scope {"host": ...}) with this token's source and types.

ALTER TABLE api_token
    ADD COLUMN ingest_source text,
    ADD COLUMN ingest_scope  jsonb,
    ADD COLUMN ingest_types  text[];

ALTER TABLE api_token ADD CONSTRAINT api_token_grant_check CHECK (
    (scopes <@ '{read,write}' AND ingest_source IS NULL AND ingest_scope IS NULL AND ingest_types IS NULL)
 OR (scopes = '{ingest}' AND ingest_source IS NOT NULL AND jsonb_typeof(ingest_scope) = 'object'
     AND ingest_scope <> '{}' AND cardinality(ingest_types) > 0)
 OR (scopes = '{enrol}' AND ingest_source IS NOT NULL AND ingest_scope IS NULL
     AND cardinality(ingest_types) > 0)
);
