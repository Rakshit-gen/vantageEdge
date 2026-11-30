DROP TRIGGER user_policy_audit ON users;
DROP TRIGGER user_lifecycle_audit ON users;
DROP TRIGGER api_key_policy_audit ON api_keys;
DROP TRIGGER api_key_lifecycle_audit ON api_keys;
DROP FUNCTION record_credential_audit_event();

-- Retain historical audit records across application rollback.
ALTER TABLE api_keys DROP CONSTRAINT api_keys_user_id_fkey;
ALTER TABLE api_keys ADD CONSTRAINT api_keys_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE SET NULL;
