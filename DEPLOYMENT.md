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
- Keep certificate mounts read-only and provision replacements before expiration. Use overlapping CA roots during rollover. Leaf and root files apply to new handshakes. Restart to apply changes to allowed identities.

## Gateway policy settings

- Set `JWT_ISSUER` and `JWT_AUDIENCE` to values issued for this deployment.
- Gateway production egress permits ports 80 and 443 by default. `UPSTREAM_EXTRA_PORTS` adds space-separated ports. `UPSTREAM_PRIVATE_CIDRS` admits space-separated RFC 1918 or IPv6 ULA ranges after reserved address checks. These settings apply across the gateway process.
- `RATE_LIMIT_FAILURE_MODE` accepts `closed`, `open` or `local`. Production defaults to `closed`, and authenticated production routes always close on quota backend failure. In local mode one token bucket caps degraded admission per gateway using `RATE_LIMIT_FALLBACK_RPS` and `RATE_LIMIT_FALLBACK_BURST`. This budget is shared by eligible traffic and multiplies with the replica count.

Production Compose, Kubernetes and Helm packaging, readiness, backup and restore automation, and a supported mixed-version upgrade policy remain open release gates.

## Configuration schema and authorization rollout

Apply migrations 000010 through 000013 during a coordinated control-plane and gateway update. Older SQL readers use `SELECT *` for routes and may reject the new scope column. Older gateways do not enforce the new gRPC scope field. Configure scoped routes only after the full fleet has been updated. Migration 000010 refuses a down migration while scoped routes exist to prevent losing authorization policy.

`required_scopes` accepts up to 32 scope names and requires all names on the selected credential. JWT routes read the verified space-delimited `scope` claim. API keys use their stored grants. Legacy `both` and explicit `either` accept either credential independently. Use `both_required` for a Bearer JWT and an `X-API-Key` header. Both credentials must belong to the routed tenant and independently meet its scope requirements. A user-bound key must match the JWT principal. Enable the new modes only after every gateway supports them.

## Trusted gateway ingress

Production requires tenant requests to use `<tenant>.<GATEWAY_DOMAIN>`. A supplied `X-Tenant-Subdomain` must agree with the hostname. Configure wildcard DNS and ingress certificates for the tenant namespace. The development hostname and header selectors remain available on development instances.

`GATEWAY_TRUSTED_PROXY_CIDRS` contains space-separated CIDRs. Only include proxy addresses controlled by the operator. Each trusted ingress hop must append its observed peer to `X-Forwarded-For`, and the nearest trusted proxy must overwrite `X-Forwarded-Proto`. Direct clients are identified by their socket address.

## Verify a tagged release

The release workflow targets Linux amd64 and arm64. Download the archive and its SPDX file alongside `checksums.txt` and `checksums.bundle`. From that directory, substitute the downloaded tag and archive name.

```sh
cosign verify-blob --bundle checksums.bundle \
  --certificate-identity "https://github.com/Rakshit-gen/vantageEdge/.github/workflows/release.yml@refs/tags/$tag" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com checksums.txt
sha256sum --check --ignore-missing checksums.txt
gh attestation verify "$archive" --repo Rakshit-gen/vantageEdge \
  --signer-workflow Rakshit-gen/vantageEdge/.github/workflows/release.yml
```

Hosted release publication and independent signature verification remain unverified.


## Readiness and cache isolation

Use `/health` for liveness and `/ready` for readiness. Readiness checks PostgreSQL, plus the authenticated configuration RPC and production quota Redis where configured for the gateway. It fails during shutdown. The production response cache is off by default. When enabling it, set `CACHE_REDIS_URL` to a dedicated Redis instance, separate from quota state. A second database number or alias to the same server does not provide eviction isolation.

Production quota Redis requires a TLS-enabled endpoint at `REDIS_HOST` and `REDIS_PORT`. Set the DNS hostname covered by its server certificate and ensure the issuer is in the gateway's trust store. Install a private issuer through the runtime trust store when applicable.

## Render single-port preview

Render Free web services cannot receive private peer traffic. For a preview on two Free web services, set these values on **both** services before redeploying:

| Variable | Value |
|---|---|
| `APP_ENV` | `production` |
| `DB_SSLMODE` | `verify-full` |
| `DB_HOST` | The certificate-matching hostname of the shared PostgreSQL endpoint |
| `CONTROL_PLANE_GRPC_ADDR` | Remove this variable |

Use the externally reachable, TLS-enabled hostname for Render Postgres. Supply database authentication through Render's environment settings. The gateway also requires a hostname-verified TLS Redis endpoint for quotas and valid Clerk JWKS, issuer and audience settings. Leave response caching disabled unless a separate TLS cache endpoint is configured. Configure the gateway domain and tenant DNS before testing tenant traffic.

The control-plane start command is `./migrator up && exec ./control-plane --config-source=postgres`. Start the gateway with `exec ./gateway --config-source=postgres` after control-plane migration succeeds. The flag overrides `GATEWAY_CONFIG_SOURCE` if present. You can also select the mode with that variable and omit the flag. Remove explicit `CONTROL_PLANE_PORT` and `GATEWAY_PORT` overrides to use Render's `PORT`. Set the health check path to `/ready` on both services. Check both readiness endpoints and then make a request against a provisioned tenant route.

In this topology the control plane opens no gRPC listener. The gateway reads committed configuration snapshots over verified PostgreSQL TLS with a five-second cache TTL. Configuration changes propagate on refresh, with the gateway's existing bounded stale behavior during dependency failure. This topology gives the gateway database access and does not have the private mTLS topology's push notifications. Keep the default gRPC configuration and provision workload certificates for deployments using private gRPC. Render Free is a preview environment with idle spin-down and single-instance limits.

### Verify an existing Render rollout

Run the read-only smoke check after Render marks both deploys live:

```sh
CONTROL_PLANE_URL=https://vantageedge.onrender.com \
GATEWAY_URL=https://vantageedge-1.onrender.com scripts/smoke-deployment.sh
```

For route verification, set `PUBLIC_ROUTE_URL` and `JWT_ROUTE_URL` to provisioned HTTPS GET routes that should return 200. Supply a fresh Clerk session token through `SMOKE_JWT` for the JWT check. The script also checks that the JWT route rejects a request without credentials. It sends the token through curl's standard input and follows no redirects.

A 503 from `/ready` means the new build should not receive traffic. Check Render logs for `Readiness dependency unavailable` and its `dependency` field. The probe response remains generic. For `quota_redis`, verify the configured TLS hostname, port and authentication with the Redis provider. A successful build or a 200 from `/health` only establishes that the process is running.

### Rehearse backup and restore

`scripts/test-bootstrap.sh` takes a custom-format PostgreSQL backup after a populated legacy upgrade, restores it into a separate disposable database, and checks that the route and migration ledger survived. Run this with the PostgreSQL client version used for the deployment. For a hosted rehearsal, restore your provider backup into a separate database and verify the schema, row counts, and a tenant request with a preview gateway. Record elapsed restore time and the backup cutoff before approving a production rollback procedure.
