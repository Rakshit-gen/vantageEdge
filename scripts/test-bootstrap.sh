#!/usr/bin/env bash
# Exercise migrations on a disposable PostgreSQL cluster using a private socket.
set -euo pipefail
cd "$(dirname "$0")/.."
repo="$PWD"
lab=$(mktemp -d /tmp/vte-bootstrap.XXXXXXXX)
trap 'pg_ctl -D "$lab/data" -m immediate -w stop >/dev/null 2>&1 || true; rm -rf "$lab"' EXIT
initdb -D "$lab/data" -U vantageedge -A trust >/dev/null
pg_ctl -D "$lab/data" -l "$lab/postgres.log" -o "-c listen_addresses='' -k $lab" -w start >/dev/null
export PGHOST="$lab" PGPORT=5432 PGUSER=vantageedge
export DB_HOST="$lab" DB_PORT=5432 DB_USER=vantageedge DB_SSLMODE=disable
go build -o "$lab/migrator" ./cmd/migrator

export DB_NAME=fresh PGDATABASE=fresh
createdb "$PGDATABASE"
"$lab/migrator" up &
first=$!
"$lab/migrator" up &
second=$!
wait "$first"
wait "$second"
psql -X -v ON_ERROR_STOP=1 -f scripts/seed.sql
test "$(psql -XAtc "SELECT count(*) FROM routes r JOIN route_origins p ON p.route_id = r.id WHERE r.cache_bypass_rules = '{}' AND p.origin_id = r.origin_id")" = 4

# Mixed-version rollback must refuse to remove credential modes in use.
psql -X -v ON_ERROR_STOP=1 -c "UPDATE routes SET auth_mode = 'both_required' WHERE path_pattern = '/api/public/posts*'"
if "$lab/migrator" down 2 >"$lab/auth-rollback.log" 2>&1; then
    echo "rollback unexpectedly removed a credential mode in use" >&2
    exit 1
fi
grep -q 'explicit credential modes' "$lab/auth-rollback.log"
test "$(psql -XAtc "SELECT auth_mode FROM routes WHERE path_pattern = '/api/public/posts*'")" = both_required
psql -X -v ON_ERROR_STOP=1 -c "UPDATE routes SET auth_mode = 'public' WHERE path_pattern = '/api/public/posts*'"
"$lab/migrator" down 2
"$lab/migrator" up

export DB_NAME=legacy PGDATABASE=legacy
createdb "$PGDATABASE"
mkdir "$lab/legacy"
cp migrations/00000[1-8]*.up.sql "$lab/legacy/"
MIGRATIONS_DIR="$lab/legacy" "$lab/migrator" up
psql -X -v ON_ERROR_STOP=1 <<'SQL'
INSERT INTO tenants (name, subdomain, clerk_org_id) VALUES ('Upgrade', 'upgrade', 'org_upgrade');
INSERT INTO origins (tenant_id, name, url)
SELECT id, 'Fixture', 'https://example.invalid' FROM tenants;
INSERT INTO routes (tenant_id, origin_id, name, path_pattern)
SELECT tenant_id, id, 'Legacy', '/legacy' FROM origins;
SQL
# Add a populated policy whose conversion would be ambiguous. A failed
# upgrade must roll back even the compatible edits before this constraint.
psql -X -v ON_ERROR_STOP=1 <<'SQL'
INSERT INTO routes (tenant_id, origin_id, name, path_pattern, cache_bypass_rules)
SELECT tenant_id, id, 'Unsupported policy', '/unsupported', '[1]'::jsonb FROM origins;
SQL
if MIGRATIONS_DIR="$repo/migrations" "$lab/migrator" up >"$lab/rejected.log" 2>&1; then
    echo "incompatible migration unexpectedly succeeded" >&2
    exit 1
fi
if ! grep -q routes_cache_bypass_rules_object "$lab/rejected.log"; then
    cat "$lab/rejected.log" >&2
    exit 1
fi
test "$(psql -XAtc "SELECT count(*) FROM schema_migrations WHERE version >= '000009'")" = 0
test "$(psql -XAtc "SELECT cache_bypass_rules FROM routes WHERE path_pattern = '/legacy'")" = '[]'
test "$(psql -XAtc "SELECT cache_bypass_rules FROM routes WHERE path_pattern = '/unsupported'")" = '[1]'
test "$(psql -XAtc "SELECT count(*) FROM route_origins")" = 0
psql -X -v ON_ERROR_STOP=1 -c "DELETE FROM routes WHERE path_pattern = '/unsupported'"
MIGRATIONS_DIR="$repo/migrations" "$lab/migrator" up
"$lab/migrator" up
test "$(psql -XAtc "SELECT count(*) FROM routes r JOIN route_origins p ON p.route_id = r.id WHERE r.path_pattern = '/legacy' AND r.cache_bypass_rules = '{}' AND p.origin_id = r.origin_id")" = 1
psql -X -v ON_ERROR_STOP=1 <<'SQL'
DO $$
BEGIN
    UPDATE routes SET cache_bypass_rules = '[1]'::jsonb;
    RAISE EXCEPTION 'non-object policy was accepted';
EXCEPTION WHEN check_violation THEN
    IF NOT EXISTS (SELECT 1 FROM routes WHERE cache_bypass_rules = '{}'::jsonb) THEN
        RAISE EXCEPTION 'valid configuration was not preserved';
    END IF;
END $$;
SQL

# Restore a custom-format backup into a separate disposable database.
pg_dump --format=custom --file="$lab/legacy.dump" "$PGDATABASE"
createdb restored
pg_restore --exit-on-error --dbname=restored "$lab/legacy.dump"
test "$(psql -XAtd restored -c "SELECT count(*) FROM routes WHERE path_pattern = '/legacy'")" = 1
test "$(psql -XAtd restored -c 'SELECT count(*) FROM schema_migrations')" = "$(psql -XAtc 'SELECT count(*) FROM schema_migrations')"

if [[ "${1:-}" == "--integration" ]]; then
    export DB_NAME=fresh PGDATABASE=fresh
    go test -count=1 -tags=integration -race ./...
fi
