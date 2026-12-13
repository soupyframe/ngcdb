-- SPDX-License-Identifier: AGPL-3.0-only

-- A CI picked as part of a whole component names that component: "added
-- through" the CI it was found from (store.Upstream). The component itself
-- is on the same change request.
ALTER TABLE change_request_ci ADD COLUMN via_ci uuid REFERENCES ci (id);
