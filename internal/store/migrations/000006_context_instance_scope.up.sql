-- SPDX-License-Identifier: AGPL-3.0-only
--
-- The scope kind for one CI is renamed from "ci" to "instance", so it can't
-- be read as "a CI type". The API still accepts "ci" and stores "instance".
ALTER TABLE config_context DROP CONSTRAINT config_context_scope_kind_check;
UPDATE config_context SET scope_kind = 'instance' WHERE scope_kind = 'ci';
ALTER TABLE config_context ADD CONSTRAINT config_context_scope_kind_check
    CHECK (scope_kind IN ('global', 'environment', 'site', 'role', 'attribute', 'tag', 'instance'));
