# Production readiness

**v1.0 qualification is incomplete.** Use the current revision for isolated development and audit verification. [AUDIT_REMEDIATION.md](AUDIT_REMEDIATION.md) lists changes, tests and outstanding findings.

| Release gate | Evidence |
|---|---|
| Local race suite and vet | Passed on Go 1.26.11. |
| Fresh schema, legacy upgrade, parallel migration | Passed on disposable local PostgreSQL. First-route HTTP forwarding and stored rewriting passed with the local integration harness. Full Compose startup and operator onboarding remain unverified. |
| Authentication, authorization and tenant isolation | Configuration transport handshake matrix passed locally. Full data-plane and administrative matrices remain unverified. |
| Configuration and revocation SLA | Unverified. PostgreSQL snapshots contain a committed revision, and gateways refresh on demand after the TTL. Two independent loopback config servers propagated a tenant suspension to three gateway caches in one integration process. Multi-process SLA measurement and revocation under partitions remain open. |
| 99.99% gateway availability objective | Proposed. Requires an agreed availability SLI, workload and observation period. No monthly availability measurement. |
| Basic proxying p99 added latency below 5 ms and at least 30% steady-state headroom | Proposed. Sustainable capacity remains unmeasured. |
| WebSocket and SSE streaming | Loopback HTTP/1 WebSocket authorization, bidirectional relay and cancellation passed. Explicit SSE delivery beyond the route timeout and lifecycle cancellation passed. Native gRPC, deployed ingress and process-level drain remain unverified. |
| Zero duplicate non-idempotent operations during retry scenarios | Unverified. |
| Zero unresolved Critical or High production blockers | Open. See the finding ledger. |
| Three gateways and two control planes with chaos and rolling upgrade | Unverified on the remediated revision. Multi-machine testing and a production pilot are outstanding. |
| 72-hour soak and disaster recovery with declared RTO/RPO | Unverified. |
| Reproducible, signed and scanned release artifacts | Unverified. |

No production deployment envelope has been established. Record topology, dependency versions, offered traffic mix, success criteria, raw observations and artifact digests for each qualification run. The preliminary verification commands are in the deployment guide.
