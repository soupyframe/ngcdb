-- SPDX-License-Identifier: AGPL-3.0-only

UPDATE relationship_type SET impact_mode = 'degraded' WHERE impact_mode = 'redundant';
ALTER TABLE relationship_type DROP CONSTRAINT relationship_type_impact_mode_check;
ALTER TABLE relationship_type ADD CONSTRAINT relationship_type_impact_mode_check
    CHECK (impact_mode IN ('full', 'degraded', 'none'));
