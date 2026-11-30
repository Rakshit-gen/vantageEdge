# Architecture

The Go gateway selects a tenant, matches an active route, authenticates, applies rate limiting and response caching, then selects an origin from the route pool and proxies the request. PostgreSQL stores tenant, origin, route and credential state. Redis stores quotas and cached responses. The gateway serves metrics and emits tracing and best-effort analytics.

The control plane exposes an administrative HTTP API and a separate configuration gRPC listener. In production the gateway uses the latter with verified workload TLS. Development also supports direct configuration reads from PostgreSQL. The gateway still uses PostgreSQL for credential and telemetry operations.

Configuration reads are collapsed per subdomain. The normal TTL is five seconds in the gateway command and the outage allowance extends usable age to 35 seconds from a successful fetch. An authoritative tenant-not-found response removes its entry. Process-local push invalidation is a hint. Policy reads use a repeatable-read PostgreSQL snapshot containing the committed configuration revision. Each control plane polls the durable PostgreSQL change feed and broadcasts tenant hints. Gateways also reconcile on demand after the TTL, and cached responses are keyed by the tenant revision. Rollback history remains pending.

Policy edits atomically allocate globally ordered revisions and update the affected tenant’s feed row. This serializes revision writes and invalidates response-cache keys for the affected tenant. A transactional outbox is appropriate if push notification must survive missed delivery. Redis Streams alone cannot atomically couple a PostgreSQL write to publication and would still require a bridge or reconciliation. This evaluation is an architecture direction awaiting implementation and measurement.

Route matching currently uses the decoded path. The proxy preserves escaped path segments and the raw query when constructing the upstream target. Standard Go mux path cleaning precedes route matching. Applications that interpret separators or dot segments differently still require a common canonicalization contract.
