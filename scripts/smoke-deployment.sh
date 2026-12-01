#!/usr/bin/env bash
# Check an already provisioned deployment without changing its state.
set -euo pipefail

: "${CONTROL_PLANE_URL:?Set the control plane HTTPS base URL}"
: "${GATEWAY_URL:?Set the gateway HTTPS base URL}"

failed=0
probe() {
    local label="$1" url="$2" want="$3" status
    shift 3
    if ! status=$(curl --disable --proto '=https' --silent --show-error --max-time 15 \
        --output /dev/null --write-out '%{http_code}' "$@" --url "$url"); then
        failed=1
        return
    fi
    printf '%s: HTTP %s (expected %s)\n' "$label" "$status" "$want"
    if [[ "$status" != "$want" ]]; then failed=1; fi
}

probe "Control plane readiness" "${CONTROL_PLANE_URL%/}/ready" 200
probe "Gateway readiness" "${GATEWAY_URL%/}/ready" 200
if [[ -n "${PUBLIC_ROUTE_URL:-}" ]]; then
    probe "Public route" "$PUBLIC_ROUTE_URL" 200
fi
if [[ -n "${JWT_ROUTE_URL:-}" ]]; then
    if [[ ! "${SMOKE_JWT:-}" =~ ^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$ ]]; then
        printf '%s\n' 'A valid token shape is required in SMOKE_JWT' >&2
        exit 2
    fi
    probe "Protected route without credentials" "$JWT_ROUTE_URL" 401
    probe "Protected route with credentials" "$JWT_ROUTE_URL" 200 \
        --header @- <<<"Authorization: Bearer $SMOKE_JWT"
fi
exit "$failed"
