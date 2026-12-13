-- SPDX-License-Identifier: AGPL-3.0-only

DROP TABLE IF EXISTS ingest_presence;
DROP TABLE IF EXISTS ingest_run;
DROP TABLE IF EXISTS api_token;
DROP TABLE IF EXISTS config_context;
DROP TABLE IF EXISTS change_log;
DROP FUNCTION IF EXISTS change_log_append_only();
DROP TABLE IF EXISTS relationship;
DROP TABLE IF EXISTS relationship_type;
DROP TABLE IF EXISTS ci_attribute_value;
DROP TABLE IF EXISTS ci;
DROP TABLE IF EXISTS ci_type;
