# Changelog

## Unreleased

- Align route cache bypass defaults with the JSON object model and repair empty legacy origin pools.
- Serialize and atomically apply migration and ledger changes. Give the migrator sole schema ownership in development Compose.
- Require workload mTLS on production configuration RPCs. Bound gRPC streams per connection, message size and shutdown.
- Bound stale configuration fallback and retire entries after an authoritative tenant deletion.
- Preserve escaped path boundaries and raw query data in upstream requests.
- Bound API-key usage write concurrency and skip analytics for unknown tenants.
- Record verification evidence and outstanding release gates. Replace unsupported performance claims with audited baseline measurements.
