-- SPDX-License-Identifier: AGPL-3.0-only

-- Fails while a policy has only require_any groups: change or delete it
-- first (through the API, so change_log has it).
ALTER TABLE policy DROP CONSTRAINT policy_require_check;
ALTER TABLE policy ADD CONSTRAINT policy_require_check CHECK (cardinality(require) > 0);
ALTER TABLE policy DROP COLUMN require_any;
ALTER TABLE policy DROP COLUMN ci_types;
