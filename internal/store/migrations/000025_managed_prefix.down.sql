-- SPDX-License-Identifier: AGPL-3.0-only

DELETE FROM ip_prefix WHERE managed_by <> '';
DROP INDEX ip_prefix_external_idx;
ALTER TABLE ip_prefix DROP CONSTRAINT ip_prefix_managed_check,
  DROP COLUMN managed_scope, DROP COLUMN external_id, DROP COLUMN managed_by;
