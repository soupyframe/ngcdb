-- SPDX-License-Identifier: AGPL-3.0-only
CREATE OR REPLACE FUNCTION change_log_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'change_log is append-only';
END;
$$;
