-- SPDX-License-Identifier: AGPL-3.0-only

-- Policies over several CI types and with alternatives:
-- "every vm and server has falcon-sensor or CrowdStrike Windows Sensor
-- installed". ci_types holds two or more types (one type stays in ci_type);
-- require_any is a JSON list of groups of filters, one of which must hold.
-- A policy needs a require filter or a require_any group.
ALTER TABLE policy ADD COLUMN ci_types text[] NOT NULL DEFAULT '{}';
ALTER TABLE policy ADD COLUMN require_any jsonb NOT NULL DEFAULT '[]'
  CHECK (jsonb_typeof(require_any) = 'array');
ALTER TABLE policy DROP CONSTRAINT policy_require_check;
ALTER TABLE policy ADD CONSTRAINT policy_require_check
  CHECK (cardinality(require) > 0 OR jsonb_array_length(require_any) > 0);
