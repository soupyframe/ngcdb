-- SPDX-License-Identifier: AGPL-3.0-only
--
-- IPAM parity with iTop: subnet fields on prefixes and
-- ranges inside them. The prefix's site is its location.
ALTER TABLE ip_prefix ADD COLUMN name text NOT NULL DEFAULT '';
ALTER TABLE ip_prefix ADD COLUMN owner text NOT NULL DEFAULT '';
-- The gateway is an address of the prefix; it is never handed out.
ALTER TABLE ip_prefix ADD COLUMN gateway inet,
    ADD CONSTRAINT ip_prefix_gateway_check CHECK (gateway IS NULL OR (
        masklen(gateway) = CASE family(gateway) WHEN 4 THEN 32 ELSE 128 END AND gateway << prefix));

-- A block of addresses kept as one record: a DHCP pool or a reserved
-- block. Ranges never overlap (checked under a table lock on write);
-- allocation skips them. They need no prefix around them.
CREATE TABLE ip_range (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    start_address inet NOT NULL
                  CHECK (masklen(start_address) = CASE family(start_address) WHEN 4 THEN 32 ELSE 128 END),
    end_address   inet NOT NULL
                  CHECK (masklen(end_address) = CASE family(end_address) WHEN 4 THEN 32 ELSE 128 END),
    status        text NOT NULL DEFAULT 'reserved' CHECK (status IN ('dhcp', 'reserved')),
    name          text NOT NULL DEFAULT '',
    description   text NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    CHECK (family(start_address) = family(end_address) AND start_address <= end_address),
    UNIQUE (start_address, end_address)
);

ALTER TABLE change_log DROP CONSTRAINT change_log_entity_check;
ALTER TABLE change_log ADD CONSTRAINT change_log_entity_check
    CHECK (entity IN ('ci_type', 'relationship_type', 'ci', 'relationship', 'config_context', 'api_token',
                      'vlan', 'ip_prefix', 'ip_address', 'policy', 'app_user', 'session', 'known_error',
                      'dismissal', 'seen_address', 'ip_range'));
