-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Config contexts can be scoped on any CI attribute: scope_kind "attribute"
-- names the attribute in scope_key and the value to match in scope_value.
ALTER TABLE config_context ADD COLUMN scope_key text NOT NULL DEFAULT '';
ALTER TABLE config_context DROP CONSTRAINT config_context_scope_kind_check;
ALTER TABLE config_context ADD CONSTRAINT config_context_scope_kind_check
    CHECK (scope_kind IN ('global', 'environment', 'site', 'role', 'attribute', 'tag', 'ci'));
ALTER TABLE config_context ADD CONSTRAINT config_context_scope_key_check
    CHECK ((scope_kind = 'attribute') = (scope_key <> ''));
DROP INDEX config_context_scope_idx;
CREATE INDEX config_context_scope_idx ON config_context (scope_kind, scope_key, scope_value);
