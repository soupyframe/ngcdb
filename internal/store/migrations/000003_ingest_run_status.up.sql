-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Ingest runs are recorded before the run's transaction starts, so a run
-- that fails as a whole (rolled back) still leaves a row. status says how it
-- ended; error holds the reason for a failed run; actor is the token.

ALTER TABLE ingest_run
    ADD COLUMN status text NOT NULL DEFAULT 'running'
        CHECK (status IN ('running', 'succeeded', 'partial', 'failed')),
    ADD COLUMN actor text NOT NULL DEFAULT '',
    ADD COLUMN error text;

-- Rows written before this migration were committed with their run, so they
-- all finished.
UPDATE ingest_run
   SET status = CASE WHEN jsonb_array_length(errors) > 0 THEN 'partial' ELSE 'succeeded' END;

CREATE INDEX ingest_run_started_idx ON ingest_run (started_at DESC);
