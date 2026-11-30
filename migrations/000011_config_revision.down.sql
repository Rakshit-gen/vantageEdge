DROP TRIGGER route_origins_config_revision ON route_origins;
DROP TRIGGER origins_config_revision ON origins;
DROP TRIGGER routes_config_revision ON routes;
DROP TRIGGER tenants_config_revision ON tenants;
DROP FUNCTION bump_config_revision();
DROP TABLE config_revision;
