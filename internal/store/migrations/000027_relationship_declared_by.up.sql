-- SPDX-License-Identifier: AGPL-3.0-only
--
-- The ingest sources whose observed edges of a relationship type count as
-- declared for edge drift: a collector that reads the relationship from a
-- resource's own configuration (Azure) rather than infers it from traffic.
ALTER TABLE relationship_type ADD COLUMN declared_by text[] NOT NULL DEFAULT '{}';
