-- SPDX-License-Identifier: AGPL-3.0-only

-- Ingest and enrolment tokens lose their grant, so revoke them first (they
-- could do nothing without it anyway, but a revoked row says so plainly).
UPDATE api_token SET revoked_at = now()
 WHERE revoked_at IS NULL AND NOT scopes <@ '{read,write}';

ALTER TABLE api_token DROP CONSTRAINT api_token_grant_check;
ALTER TABLE api_token
    DROP COLUMN ingest_types,
    DROP COLUMN ingest_scope,
    DROP COLUMN ingest_source;
