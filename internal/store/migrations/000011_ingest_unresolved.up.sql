-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Edges given by address that found no single target: a run's
-- unknown dependencies, kept for review beside its errors. Not errors: a
-- run with only these still succeeds.
ALTER TABLE ingest_run ADD COLUMN unresolved jsonb NOT NULL DEFAULT '[]';
