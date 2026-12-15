-- SPDX-License-Identifier: AGPL-3.0-only
DROP TRIGGER IF EXISTS attribute_address_update ON ci_attribute_value;
DROP TRIGGER IF EXISTS attribute_address_insert ON ci_attribute_value;
DROP FUNCTION IF EXISTS attribute_address_sync();
DROP FUNCTION IF EXISTS value_addresses(jsonb);
DROP TABLE IF EXISTS attribute_address;
