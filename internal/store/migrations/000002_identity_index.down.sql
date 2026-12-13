-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Fails if any stored value is too large for a btree entry; that is the limit
-- the up migration removed.

DROP INDEX ci_attribute_value_key_hash_idx;
CREATE INDEX ci_attribute_value_key_value_idx ON ci_attribute_value (key, value);
