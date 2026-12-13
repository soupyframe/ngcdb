-- SPDX-License-Identifier: AGPL-3.0-only
ALTER TABLE config_context DROP CONSTRAINT config_context_scope_kind_check;
UPDATE config_context SET scope_kind = 'ci' WHERE scope_kind = 'instance';
ALTER TABLE config_context ADD CONSTRAINT config_context_scope_kind_check
    CHECK (scope_kind IN ('global', 'environment', 'site', 'role', 'attribute', 'tag', 'ci'));
