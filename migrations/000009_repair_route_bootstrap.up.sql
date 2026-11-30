-- Convert the previous empty default and nulls. Preserve configured objects.
ALTER TABLE routes ALTER COLUMN cache_bypass_rules SET DEFAULT '{}'::jsonb;
UPDATE routes
SET cache_bypass_rules = '{}'::jsonb
WHERE cache_bypass_rules IS NULL OR cache_bypass_rules IN ('[]'::jsonb, 'null'::jsonb);

-- Reject other incompatible values instead of silently discarding policy.
ALTER TABLE routes ALTER COLUMN cache_bypass_rules SET NOT NULL;
ALTER TABLE routes ADD CONSTRAINT routes_cache_bypass_rules_object
    CHECK (jsonb_typeof(cache_bypass_rules) = 'object');

-- Repair routes inserted after origin pools were introduced. Keep existing
-- nonempty pools intact, including those with a different selected origin.
INSERT INTO route_origins (route_id, origin_id)
SELECT r.id, r.origin_id
FROM routes r
JOIN origins o ON o.id = r.origin_id AND o.tenant_id = r.tenant_id
WHERE NOT EXISTS (SELECT 1 FROM route_origins ro WHERE ro.route_id = r.id)
ON CONFLICT (route_id, origin_id) DO NOTHING;
