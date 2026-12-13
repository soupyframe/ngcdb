-- SPDX-License-Identifier: AGPL-3.0-only
--
-- The identity lookup index held the whole jsonb value, and a btree entry is
-- limited to about 2.7 kB: writing a larger attribute value (a long list, a
-- block of text) failed with "index row size exceeds btree maximum". Index a
-- fixed-size hash of the value instead; the lookup compares the hash, then the
-- value itself.

DROP INDEX ci_attribute_value_key_value_idx;
CREATE INDEX ci_attribute_value_key_hash_idx ON ci_attribute_value (key, md5(value::text));
