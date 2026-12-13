-- SPDX-License-Identifier: AGPL-3.0-only

DROP INDEX ingest_run_started_idx;
ALTER TABLE ingest_run DROP COLUMN error, DROP COLUMN actor, DROP COLUMN status;
