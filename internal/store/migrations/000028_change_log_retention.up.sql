-- SPDX-License-Identifier: AGPL-3.0-only
--
-- change_log stays append-only for every write, with one exception:
-- the retention purge (store.PurgeObservedChanges) deletes
-- old rows that only record what a collector observed. It sets
-- ngcdb.change_log_purge for its own transaction; any other DELETE, every
-- UPDATE and TRUNCATE are still refused.
CREATE OR REPLACE FUNCTION change_log_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' AND current_setting('ngcdb.change_log_purge', true) = 'on' THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'change_log is append-only';
END;
$$;
