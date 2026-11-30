# Operations runbook

## Migration failure

Preserve migrator logs and inspect the schema ledger. The command rolls back the whole invocation on failure. Migration 000009 converts empty arrays and nulls in route bypass settings. If a nonempty array or another non-object value blocks migration, review the stored policy with its owner before making a data change. Record the resulting schema version.

## Configuration fetch failures

Check TLS validity and trust, the configured server DNS name, client URI SAN allowlisting, gRPC bind address and database reachability. Compare results from every replica using the same test tenant. An authoritative missing tenant clears its cached entry. During fetch outages a warm configuration can remain usable for 30 seconds after the normal TTL. The current metrics do not establish a propagation SLA.

## Dependency and traffic failures

Check gateway status, error and duration series before restarting services. During Redis failure, inspect `vantageedge_gateway_quota_degraded_total`. The default production policy returns 503 for rate-limited traffic when quota checks fail. An explicitly configured public-route exception may admit traffic under degraded conditions. During PostgreSQL authentication lookup failures a protected route can return 401 for a valid credential. Treat those symptoms as potentially dependency-related and verify the dependencies before making credential or quota changes.

API-key usage writing is best effort with eight in-flight slots per validator. Analytics skips unknown tenants and can drop traffic records under contention. These counters cannot replace durable administrative audit records.

For qualification incidents preserve timestamps, replica identity, artifact SHA, deployment settings, offered load and error reports. Use disposable targets for fault injection. Restore and failover timings remain unverified.
