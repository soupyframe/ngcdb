-- SPDX-License-Identifier: AGPL-3.0-only

-- Fails if a revoked token shares its name with another token; rename or
-- remove those rows first.
DROP INDEX api_token_active_name_key;
ALTER TABLE api_token ADD CONSTRAINT api_token_name_key UNIQUE (name);
