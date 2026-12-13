-- SPDX-License-Identifier: AGPL-3.0-only
--
-- IPAM: VLANs, prefixes and IP address records, typed tables
-- managed through the API, every change in change_log. Addresses a CI uses
-- are not copied here: they stay in the CI's attributes (any property with
-- format ipv4/ipv6), and IPAM queries read both. An ip_address row is a
-- record someone keeps on purpose: a reservation, a DHCP range member, a
-- device that is not a CI, or an assignment with a DNS name.

CREATE TABLE vlan (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    vid         integer NOT NULL CHECK (vid BETWEEN 1 AND 4094),
    name        text NOT NULL CHECK (name <> ''),
    site        text NOT NULL DEFAULT '',
    description text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (site, vid)
);

CREATE TABLE ip_prefix (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    prefix      cidr NOT NULL UNIQUE,
    status      text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'reserved', 'deprecated')),
    vlan_id     uuid REFERENCES vlan (id) ON DELETE RESTRICT,
    site        text NOT NULL DEFAULT '',
    description text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
-- "Which prefixes contain this address": prefix >>= address.
CREATE INDEX ip_prefix_prefix_idx ON ip_prefix USING gist (prefix inet_ops);

CREATE TABLE ip_address (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    address     inet NOT NULL UNIQUE
                CHECK (masklen(address) = CASE family(address) WHEN 4 THEN 32 ELSE 128 END),
    status      text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'reserved', 'dhcp', 'deprecated')),
    ci_id       uuid REFERENCES ci (id) ON DELETE RESTRICT,
    dns_name    text NOT NULL DEFAULT '',
    description text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ip_address_address_idx ON ip_address USING gist (address inet_ops);
CREATE INDEX ip_address_ci_idx ON ip_address (ci_id);

ALTER TABLE change_log DROP CONSTRAINT change_log_entity_check;
ALTER TABLE change_log ADD CONSTRAINT change_log_entity_check
    CHECK (entity IN ('ci_type', 'relationship_type', 'ci', 'relationship', 'config_context', 'api_token',
                      'vlan', 'ip_prefix', 'ip_address'));
