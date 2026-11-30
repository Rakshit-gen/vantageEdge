DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM routes WHERE cardinality(required_scopes) > 0) THEN
        RAISE EXCEPTION 'remove configured required scopes before rolling back migration 000010';
    END IF;
END $$;
ALTER TABLE routes DROP COLUMN required_scopes;
