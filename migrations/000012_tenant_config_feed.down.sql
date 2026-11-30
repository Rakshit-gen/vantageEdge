DROP TRIGGER tenants_config_revision ON tenants;
DROP TRIGGER routes_config_revision ON routes;
DROP TRIGGER origins_config_revision ON origins;
DROP TRIGGER route_origins_config_revision ON route_origins;
DROP FUNCTION record_tenant_config_revision();
DROP TABLE tenant_config_feed;

CREATE FUNCTION bump_config_revision() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    UPDATE config_revision SET revision = revision + 1 WHERE singleton;
    RETURN NULL;
END;
$$;
CREATE TRIGGER tenants_config_revision AFTER INSERT OR UPDATE OR DELETE ON tenants
    FOR EACH STATEMENT EXECUTE FUNCTION bump_config_revision();
CREATE TRIGGER routes_config_revision AFTER INSERT OR UPDATE OR DELETE ON routes
    FOR EACH STATEMENT EXECUTE FUNCTION bump_config_revision();
CREATE TRIGGER origins_config_revision AFTER INSERT OR UPDATE OR DELETE ON origins
    FOR EACH STATEMENT EXECUTE FUNCTION bump_config_revision();
CREATE TRIGGER route_origins_config_revision AFTER INSERT OR UPDATE OR DELETE ON route_origins
    FOR EACH STATEMENT EXECUTE FUNCTION bump_config_revision();
