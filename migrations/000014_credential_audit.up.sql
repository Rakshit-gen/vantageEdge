ALTER TABLE api_keys DROP CONSTRAINT api_keys_user_id_fkey;
ALTER TABLE api_keys ADD CONSTRAINT api_keys_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

CREATE TABLE IF NOT EXISTS credential_audit_events (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    occurred_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    database_actor NAME NOT NULL DEFAULT session_user,
    tenant_id UUID NOT NULL,
    resource_type TEXT NOT NULL,
    resource_id UUID NOT NULL,
    operation TEXT NOT NULL CHECK (operation IN ('INSERT', 'UPDATE', 'DELETE'))
);
CREATE INDEX IF NOT EXISTS credential_audit_events_tenant_id_idx
    ON credential_audit_events (tenant_id, id DESC);

CREATE FUNCTION record_credential_audit_event() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        INSERT INTO credential_audit_events (tenant_id, resource_type, resource_id, operation)
        VALUES (OLD.tenant_id, TG_TABLE_NAME, OLD.id, TG_OP);
    ELSE
        INSERT INTO credential_audit_events (tenant_id, resource_type, resource_id, operation)
        VALUES (NEW.tenant_id, TG_TABLE_NAME, NEW.id, TG_OP);
    END IF;
    RETURN NULL;
END;
$$;

CREATE TRIGGER api_key_lifecycle_audit AFTER INSERT OR DELETE ON api_keys
    FOR EACH ROW EXECUTE FUNCTION record_credential_audit_event();
CREATE TRIGGER api_key_policy_audit AFTER UPDATE ON api_keys
    FOR EACH ROW WHEN (
        (OLD.tenant_id, OLD.user_id, OLD.is_active, OLD.expires_at, OLD.scopes, OLD.key_hash)
        IS DISTINCT FROM
        (NEW.tenant_id, NEW.user_id, NEW.is_active, NEW.expires_at, NEW.scopes, NEW.key_hash)
    ) EXECUTE FUNCTION record_credential_audit_event();

CREATE TRIGGER user_lifecycle_audit AFTER INSERT OR DELETE ON users
    FOR EACH ROW EXECUTE FUNCTION record_credential_audit_event();
CREATE TRIGGER user_policy_audit AFTER UPDATE ON users
    FOR EACH ROW WHEN (
        (OLD.tenant_id, OLD.clerk_user_id, OLD.role, OLD.status)
        IS DISTINCT FROM
        (NEW.tenant_id, NEW.clerk_user_id, NEW.role, NEW.status)
    ) EXECUTE FUNCTION record_credential_audit_event();
