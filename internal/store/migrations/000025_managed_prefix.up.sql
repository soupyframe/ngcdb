-- SPDX-License-Identifier: AGPL-3.0-only

-- Prefixes another system masters: an Azure VNet's address
-- space and its subnets, written by collect-azure through
-- PUT /api/managed-prefixes/{source}. managed_by is that source and
-- external_id its key for the prefix (the subnet's ARM ID and CIDR);
-- managed_scope the snapshot it belongs to ({"subscription": …}). They are
-- read-only in ngcdb: edits, deletes and allocations are refused.
ALTER TABLE ip_prefix
  ADD COLUMN managed_by    text NOT NULL DEFAULT '',
  ADD COLUMN external_id   text NOT NULL DEFAULT '',
  ADD COLUMN managed_scope jsonb,
  ADD CONSTRAINT ip_prefix_managed_check CHECK (
    (managed_by = '') = (external_id = '') AND (managed_by = '') = (managed_scope IS NULL));
CREATE UNIQUE INDEX ip_prefix_external_idx ON ip_prefix (managed_by, external_id) WHERE managed_by <> '';
