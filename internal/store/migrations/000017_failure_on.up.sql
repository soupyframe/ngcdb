-- SPDX-License-Identifier: AGPL-3.0-only
--
-- A reported failure may be of a CI as it runs on another:
-- an application whose service stopped on one of its hosts. on_ci is that
-- host; NULL means the whole CI.
ALTER TABLE reported_failure ADD COLUMN on_ci uuid REFERENCES ci (id);
ALTER TABLE reported_failure DROP CONSTRAINT reported_failure_pkey;
CREATE UNIQUE INDEX reported_failure_key ON reported_failure (source, ci_id, on_ci, ref) NULLS NOT DISTINCT;
