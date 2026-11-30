# Security

Report suspected vulnerabilities privately to the repository maintainers, using GitHub private vulnerability reporting where enabled. Include the affected commit, impact, and the smallest useful description. Share credential material and customer data only through a mutually agreed secure channel.

Production configuration RPC requires TLS 1.3, a server certificate matching the configured DNS name, and a CA-verified client certificate with an exact allowlisted URI SAN. Every allowed gateway identity can retrieve configuration for any tenant. Use dedicated workload trust roots. Leaf files are reloaded at each handshake and must be within their validity period. Existing connections can outlive leaf expiry until drained. CA and allowlist changes take effect after process restart.

Upstream egress controls, end-to-end tenant authorization, ingress trust, cache guarantees and release supply-chain verification remain open. See [AUDIT_REMEDIATION.md](AUDIT_REMEDIATION.md) for the current evidence.
