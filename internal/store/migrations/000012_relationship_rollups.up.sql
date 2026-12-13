-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Roll-up rules on a relationship type: chains of edges
-- that imply the relationship, so observed traffic rolls up to depends_on
-- and can be compared with declared dependencies (edge drift). Data, like
-- the impact rule; the roll-ups themselves are computed on request.
ALTER TABLE relationship_type ADD COLUMN rollups jsonb NOT NULL DEFAULT '[]';
