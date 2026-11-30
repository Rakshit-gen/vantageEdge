# Deployment and verification

The native quickstart and current Compose configuration are development entry points. Compose assigns schema ownership to the one-shot migrator. Existing database volumes retain their data. For PostgreSQL initialized by a previous procedure, confirm the migration ledger matches the actual schema before upgrading.

Run these checks from the backend checkout with a Go toolchain and PostgreSQL executables on PATH. The bootstrap script owns a temporary PostgreSQL cluster and never needs access to an existing database.

```sh
scripts/test-bootstrap.sh
go test -race ./...
go vet ./...
```

The race suite starts temporary loopback test listeners. The bootstrap suite verifies SQL state and schema rejection, with operator first-request verification tracked separately.

## Config RPC settings

Both services need `CONFIG_RPC_CA_FILE`, `CONFIG_RPC_CERT_FILE`, and `CONFIG_RPC_KEY_FILE`. Supply separate leaves with the appropriate server or client extended key usage.

- Gateway requires `CONTROL_PLANE_GRPC_ADDR` and `CONFIG_RPC_SERVER_NAME`.
- Control plane requires space-separated URI SANs in `CONFIG_RPC_GATEWAY_IDENTITIES`.
- Control plane production bind defaults to loopback. Set `CONFIG_RPC_BIND_HOST` to an intended private interface for remote gateways and enforce the boundary on the network.
- Keep certificate mounts read-only and provision replacements before expiration. Restart to apply changes to trust roots and allowed identities.

## Gateway policy settings

- Set `JWT_ISSUER` and `JWT_AUDIENCE` to values issued for this deployment.
- Gateway production egress permits ports 80 and 443 by default. `UPSTREAM_EXTRA_PORTS` adds space-separated ports. `UPSTREAM_PRIVATE_CIDRS` admits space-separated RFC 1918 or IPv6 ULA ranges after reserved address checks. These settings apply across the gateway process.
- `RATE_LIMIT_FAILURE_MODE` accepts `closed`, `open` or `local`. Production defaults to `closed`, and authenticated production routes always close on quota backend failure. In local mode one token bucket caps degraded admission per gateway using `RATE_LIMIT_FALLBACK_RPS` and `RATE_LIMIT_FALLBACK_BURST`. This budget is shared by eligible traffic and multiplies with the replica count.

Production Compose, Kubernetes and Helm packaging, readiness, backup and restore automation, and a supported mixed-version upgrade policy remain open release gates.
