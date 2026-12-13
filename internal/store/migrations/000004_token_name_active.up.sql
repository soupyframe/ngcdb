-- SPDX-License-Identifier: AGPL-3.0-only

-- A token name is unique among tokens that are not revoked, so a person or
-- collector whose token was revoked can be given a new one under the same
-- name. Revoked rows stay (their history is in change_log by token id).
ALTER TABLE api_token DROP CONSTRAINT api_token_name_key;
CREATE UNIQUE INDEX api_token_active_name_key ON api_token (name) WHERE revoked_at IS NULL;
