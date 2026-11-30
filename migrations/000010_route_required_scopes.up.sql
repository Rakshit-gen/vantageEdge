ALTER TABLE routes ADD COLUMN required_scopes TEXT[] NOT NULL DEFAULT '{}';
ALTER TABLE routes ADD CONSTRAINT routes_required_scopes_valid
    CHECK (cardinality(required_scopes) <= 32
        AND array_position(required_scopes, NULL) IS NULL
        AND (cardinality(required_scopes) = 0 OR auth_mode IS DISTINCT FROM 'public'));
