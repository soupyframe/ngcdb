-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Fails while any attribute-scoped context exists; delete those first.
DROP INDEX config_context_scope_idx;
CREATE INDEX config_context_scope_idx ON config_context (scope_kind, scope_value);
ALTER TABLE config_context DROP CONSTRAINT config_context_scope_key_check;
ALTER TABLE config_context DROP CONSTRAINT config_context_scope_kind_check;
ALTER TABLE config_context ADD CONSTRAINT config_context_scope_kind_check
    CHECK (scope_kind IN ('global', 'environment', 'site', 'role', 'tag', 'ci'));
ALTER TABLE config_context DROP COLUMN scope_key;
