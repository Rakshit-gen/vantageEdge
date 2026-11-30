# Changelog

## Unreleased

- Align route cache bypass defaults with the JSON object model and repair empty legacy origin pools.
- Serialize and atomically apply migration and ledger changes. Give the migrator sole schema ownership in development Compose.
- Require workload mTLS on production configuration RPCs. Bound gRPC streams per connection, message size and shutdown.
- Bound stale configuration fallback and retire entries after an authoritative tenant deletion.
- Preserve escaped path boundaries and raw query data in upstream requests.
- Bound API-key usage write concurrency and skip analytics for unknown tenants.
- Apply a shared production egress policy to proxy requests and health checks.
- Require production JWT issuer, audience and expiry, and an active gateway JWT principal.
- Add explicit quota outage policies and degraded-admission metrics.
- Add conservative response cache admission rules.
- Record verification evidence and outstanding release gates. Replace unsupported performance claims with audited baseline measurements.
