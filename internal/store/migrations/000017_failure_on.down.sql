-- SPDX-License-Identifier: AGPL-3.0-only

-- Reports on one host have no older form; the NMS reports again.
DELETE FROM reported_failure WHERE on_ci IS NOT NULL;
DROP INDEX reported_failure_key;
ALTER TABLE reported_failure DROP COLUMN on_ci;
ALTER TABLE reported_failure ADD PRIMARY KEY (source, ci_id, ref);
