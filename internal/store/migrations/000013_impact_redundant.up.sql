-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Impact mode "redundant" (docs/modelling.md section 6): the CI
-- the failure spreads to is fully affected only when every CI it reaches
-- through edges of that type is, and degraded while some remain (a
-- cluster and its members).
ALTER TABLE relationship_type DROP CONSTRAINT relationship_type_impact_mode_check;
ALTER TABLE relationship_type ADD CONSTRAINT relationship_type_impact_mode_check
    CHECK (impact_mode IN ('full', 'degraded', 'redundant', 'none'));
