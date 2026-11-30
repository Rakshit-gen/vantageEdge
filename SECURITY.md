# Security

Report suspected vulnerabilities privately to the repository maintainers, using GitHub private vulnerability reporting where enabled. Include the affected commit, impact, and the smallest useful description. Share credential material and customer data only through a mutually agreed secure channel.

Production configuration RPC requires TLS 1.3, a server certificate matching the configured DNS name, and a CA-verified client certificate with an exact allowlisted URI SAN. Every allowed gateway identity can retrieve configuration for any tenant. Use dedicated workload trust roots. Leaf and CA files reload at each handshake. Connections close when the authenticated peer certificate expires. Removing a CA takes effect for new handshakes, and existing connections follow the connection-age and expiry limits. Restart to change the URI allowlist.

Production proxy and health transports admit HTTP and HTTPS, check destination ports and resolved addresses, and connect using the validated IP while retaining TLS server-name verification. Private address ranges require explicit operator permission. The production health checker does not follow redirects. Network-level egress restrictions remain a deployment requirement.

Production JWT validation requires a configured issuer and audience, a signed token with expiration and, for gateway JWT authorization, an active user. End-to-end tenant and scope authorization, ingress trust, cache guarantees and release supply-chain verification remain open. See [AUDIT_REMEDIATION.md](AUDIT_REMEDIATION.md) for the current evidence.
