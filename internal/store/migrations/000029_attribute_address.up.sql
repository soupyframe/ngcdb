-- SPDX-License-Identifier: AGPL-3.0-only
--
-- The IP addresses in CIs' attribute values, one row each, so finding who
-- uses an address is an index lookup instead of a pass over every CI.
-- Derived data: triggers on ci_attribute_value keep it, nothing else writes
-- it, and it has no change_log rows. It holds whatever reads as an address
-- under any key; which keys count as addresses is the type's schema's to
-- say (format ipv4 or ipv6), and is checked when reading, so a schema
-- change needs nothing here.
CREATE TABLE attribute_address (
    ci_id   uuid NOT NULL,
    key     text NOT NULL,
    kind    text NOT NULL,
    source  text NOT NULL,
    address inet NOT NULL,
    PRIMARY KEY (ci_id, key, kind, source, address),
    FOREIGN KEY (ci_id, key, kind, source)
        REFERENCES ci_attribute_value (ci_id, key, kind, source) ON DELETE CASCADE
);
CREATE INDEX attribute_address_address_idx ON attribute_address (address);

-- The addresses in a value that is one, or a list holding some. An IPv4
-- address mapped into IPv6 (::ffff:192.0.2.1) is the IPv4 address.
CREATE FUNCTION value_addresses(value jsonb) RETURNS SETOF inet
LANGUAGE sql STABLE AS $$
    SELECT DISTINCT CASE WHEN a <<= '::ffff:0:0/96' THEN substr(host(a), 8)::inet ELSE a END
      FROM (SELECT CASE WHEN t ~ '^[0-9A-Fa-f:.]{2,45}$' AND pg_input_is_valid(t, 'inet') THEN t::inet END AS a
              FROM (SELECT e #>> '{}' AS t
                      FROM jsonb_array_elements(CASE jsonb_typeof(value)
                               WHEN 'array' THEN value
                               WHEN 'string' THEN jsonb_build_array(value)
                               ELSE '[]' END) AS e
                     WHERE jsonb_typeof(e) = 'string') AS texts) AS parsed
     WHERE a IS NOT NULL
$$;

CREATE FUNCTION attribute_address_sync() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        DELETE FROM attribute_address
         WHERE ci_id = NEW.ci_id AND key = NEW.key AND kind = NEW.kind AND source = NEW.source;
    END IF;
    INSERT INTO attribute_address (ci_id, key, kind, source, address)
    SELECT NEW.ci_id, NEW.key, NEW.kind, NEW.source, a FROM value_addresses(NEW.value) AS a;
    RETURN NULL;
END;
$$;

-- Numbers, booleans and objects hold no address: don't call the function.
CREATE TRIGGER attribute_address_insert AFTER INSERT ON ci_attribute_value
    FOR EACH ROW WHEN (jsonb_typeof(NEW.value) IN ('string', 'array'))
    EXECUTE FUNCTION attribute_address_sync();
CREATE TRIGGER attribute_address_update AFTER UPDATE OF value ON ci_attribute_value
    FOR EACH ROW WHEN (OLD.value IS DISTINCT FROM NEW.value)
    EXECUTE FUNCTION attribute_address_sync();

INSERT INTO attribute_address (ci_id, key, kind, source, address)
SELECT v.ci_id, v.key, v.kind, v.source, a
  FROM ci_attribute_value v CROSS JOIN LATERAL value_addresses(v.value) AS a;
