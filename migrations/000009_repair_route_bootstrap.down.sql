ALTER TABLE routes DROP CONSTRAINT routes_cache_bypass_rules_object;
ALTER TABLE routes ALTER COLUMN cache_bypass_rules DROP NOT NULL;
ALTER TABLE routes ALTER COLUMN cache_bypass_rules SET DEFAULT '[]'::jsonb;
-- Keep repaired values and associations so prior binaries can still read them.
