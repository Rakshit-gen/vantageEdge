# Changelog

## Unreleased

- Restore GitHub build, race, integration, container and production-program vulnerability checks.
- Use Go 1.26.11, patched dependencies and pinned nonroot runtime images.
- Enforce route scopes, active credential owners and administrative roles. Return 503 for unavailable PostgreSQL credential lookups.
- Read committed, revisioned configuration snapshots and include revisions in cached response identity.
- Forward upstream trailers, abort incomplete responses and bound application retries.
- Batch API-key usage increments and expose dropped usage metrics.
- Enforce production tenant hostnames and trust client forwarding data only from configured proxy CIDRs.
- Reject ambiguous paths and malformed configuration snapshots.
- Apply origin freshness and Age when storing and replaying shared cached responses.
- Honor inactive route creation and retain active-by-default behavior.
- Configure tag-triggered builds with signed checksums, SPDX SBOMs and provenance.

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
