DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM routes WHERE auth_mode::text IN ('either', 'both_required')) THEN
        RAISE EXCEPTION 'remove routes using the explicit credential modes before rolling back migration 000013';
    END IF;
END $$;
ALTER TABLE routes DROP CONSTRAINT routes_required_scopes_valid;
ALTER TABLE routes ALTER COLUMN auth_mode DROP DEFAULT;
ALTER TYPE auth_mode RENAME TO auth_mode_with_explicit_credentials;
CREATE TYPE auth_mode AS ENUM ('public', 'jwt_required', 'apikey_required', 'both');
ALTER TABLE routes ALTER COLUMN auth_mode TYPE auth_mode USING auth_mode::text::auth_mode;
ALTER TABLE routes ALTER COLUMN auth_mode SET DEFAULT 'jwt_required';
ALTER TABLE routes ADD CONSTRAINT routes_required_scopes_valid
    CHECK (cardinality(required_scopes) <= 32
        AND array_position(required_scopes, NULL) IS NULL
        AND (cardinality(required_scopes) = 0 OR auth_mode IS DISTINCT FROM 'public'));
DROP TYPE auth_mode_with_explicit_credentials;
