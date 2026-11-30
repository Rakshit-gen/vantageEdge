# Operations runbook

## Migration failure

Preserve migrator logs and inspect the schema ledger. The command rolls back the whole invocation on failure. Migration 000009 converts empty arrays and nulls in route bypass settings. If a nonempty array or another non-object value blocks migration, review the stored policy with its owner before making a data change. Record the resulting schema version.

## Configuration fetch failures

Check TLS validity and trust, the configured server DNS name, client URI SAN allowlisting, gRPC bind address and database reachability. Compare results from every replica using the same test tenant. An authoritative missing tenant clears its cached entry. During fetch outages only explicitly public, unmetered GET and HEAD service can use warm configuration for up to 30 seconds after the normal TTL. The current metrics do not establish a propagation SLA.

## Dependency and traffic failures

Check gateway status, error and duration series before restarting services. During Redis failure, inspect `vantageedge_gateway_quota_degraded_total`. The default production policy returns 503 for rate-limited traffic when quota checks fail. An explicitly configured public-route exception may admit traffic under degraded conditions. A PostgreSQL credential lookup failure returns 503. An invalid credential returns 401 and an authenticated principal missing route scopes returns 403. Treat those symptoms as potentially dependency-related and verify the dependencies before making credential or quota changes.

API-key usage is batched with one writer per validator and up to 1,024 pending distinct keys. Inspect `vantageedge_gateway_api_key_usage_dropped_total` for capacity drops and failed batches. Pending data is ephemeral and may be lost when the process exits. Analytics skips unknown tenants and can drop traffic records under contention. These counters cannot replace durable administrative audit records.

For qualification incidents preserve timestamps, replica identity, artifact SHA, deployment settings, offered load and error reports. Use disposable targets for fault injection. Restore and failover timings remain unverified.

Request analytics drops on queue saturation or batch write failure. Inspect `vantageedge_gateway_request_logs_dropped_total`. The gateway stages up to 1,024 entries and writes at most 128 per batch.

## Gateway credential freshness

Each gateway keeps up to 4,096 positive API-key lookups and 4,096 positive user membership lookups. Entries expire five seconds from the start of the database read. A hit does not extend the deadline. An API key's own expiration is checked on every use, and JWT signature, claims and expiry validation still run on every JWT request.

When gateways read from the PostgreSQL primary, newly authorized requests can continue to use a cached positive grant for up to five seconds after its revocation commits. After expiration the gateway rereads PostgreSQL and returns an authentication dependency error if the lookup fails. The window applies to credential lookups. Tenant configuration propagation and requests or streams already authorized have separate lifecycles. The control plane continues to use uncached credential validation.

## Credential change audit

Migration 000014 writes user and API-key lifecycle and authorization-policy mutations to `credential_audit_events` in the same PostgreSQL transaction. Events contain tenant and resource IDs, operation, timestamp and PostgreSQL session role. End-user attribution requires separate application-level auditing. The table retains records after tenant removal and across migration rollback. A schema rollback disables new capture and restores the legacy user/key delete relationship. Include audit rows in database backups and restrict read access to authorized operators. Retention and tamper-resistant export are outstanding.
