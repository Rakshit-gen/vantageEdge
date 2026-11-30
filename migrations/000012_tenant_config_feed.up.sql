-- Latest committed revision per tenant, including deletion tombstones.
CREATE TABLE tenant_config_feed (
    tenant_id UUID PRIMARY KEY,
    revision BIGINT NOT NULL CHECK (revision >= 0)
);
CREATE INDEX tenant_config_feed_revision ON tenant_config_feed (revision);
WITH previous AS (
    SELECT revision FROM config_revision WHERE singleton FOR UPDATE
), allocated AS (
    UPDATE config_revision SET revision = previous.revision + (SELECT count(*) FROM tenants)
    FROM previous WHERE singleton RETURNING previous.revision
)
INSERT INTO tenant_config_feed (tenant_id, revision)
SELECT tenants.id, allocated.revision + row_number() OVER (ORDER BY tenants.id)
FROM tenants CROSS JOIN allocated;

DROP TRIGGER tenants_config_revision ON tenants;
DROP TRIGGER routes_config_revision ON routes;
DROP TRIGGER origins_config_revision ON origins;
DROP TRIGGER route_origins_config_revision ON route_origins;
DROP FUNCTION bump_config_revision();

CREATE FUNCTION record_tenant_config_revision() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
    tenant UUID;
    next_revision BIGINT;
BEGIN
    IF TG_TABLE_NAME = 'tenants' THEN
        tenant := COALESCE(NEW.id, OLD.id);
    ELSIF TG_TABLE_NAME = 'route_origins' THEN
        SELECT tenant_id INTO tenant FROM routes WHERE id = COALESCE(NEW.route_id, OLD.route_id);
    ELSE
        tenant := COALESCE(NEW.tenant_id, OLD.tenant_id);
    END IF;
    IF tenant IS NULL THEN
        -- A cascading pool deletion can run after its parent route is gone.
        -- The parent route's trigger records the change.
        RETURN NULL;
    END IF;
    UPDATE config_revision SET revision = revision + 1 WHERE singleton RETURNING revision INTO next_revision;
    INSERT INTO tenant_config_feed (tenant_id, revision) VALUES (tenant, next_revision)
    ON CONFLICT (tenant_id) DO UPDATE SET revision = EXCLUDED.revision;
    RETURN NULL;
END;
$$;

CREATE TRIGGER tenants_config_revision AFTER INSERT OR UPDATE OR DELETE ON tenants
    FOR EACH ROW EXECUTE FUNCTION record_tenant_config_revision();
CREATE TRIGGER routes_config_revision AFTER INSERT OR UPDATE OR DELETE ON routes
    FOR EACH ROW EXECUTE FUNCTION record_tenant_config_revision();
CREATE TRIGGER origins_config_revision AFTER INSERT OR UPDATE OR DELETE ON origins
    FOR EACH ROW EXECUTE FUNCTION record_tenant_config_revision();
CREATE TRIGGER route_origins_config_revision AFTER INSERT OR UPDATE OR DELETE ON route_origins
    FOR EACH ROW EXECUTE FUNCTION record_tenant_config_revision();
