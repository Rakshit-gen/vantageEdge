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

Production Compose, Kubernetes and Helm packaging, readiness, backup and restore automation, and a supported mixed-version upgrade policy remain open release gates.
