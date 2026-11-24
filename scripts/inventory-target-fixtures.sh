#!/bin/sh
# Optional offline acceptance against release images already on this host.
# No published ports, source exports, persistent volumes, or service keys.
set -eu
case "${1:-}" in cpa|sub2api) target=$1;; *) echo 'usage: inventory-target-fixtures.sh cpa|sub2api' >&2; exit 2;; esac
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
fixture_dir=$(mktemp -d "${TMPDIR:-/tmp}/tosub2-fixture.XXXXXXXX")
fixture_id=$(basename "$fixture_dir" | tr '[:upper:].' '[:lower:]-')
app="$fixture_id-app"
db="$fixture_id-db"
redis="$fixture_id-redis"
network="$fixture_id-network"
cleanup(){
  docker rm -fv "$app" "$db" "$redis" >/dev/null 2>&1 || true
  docker network rm "$network" >/dev/null 2>&1 || true
  rm -rf "$fixture_dir"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
cd "$root"
if [ "$target" = cpa ]; then
  image=${CPA_FIXTURE_IMAGE:-cliproxyapi:8.0.76-local}
else
  image=${SUB2API_FIXTURE_IMAGE:-sub2api-cengyj:6b27cec}
fi
arch=$(docker image inspect "$image" --format '{{.Architecture}}')
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$fixture_dir/probe" ./internal/inventoryremote
if [ "$target" = cpa ]; then
  cat > "$fixture_dir/config.yaml" <<'YAML'
server:
  host: 127.0.0.1
  port: 8317
management:
  allow-remote: false
  secret-key: disposable-inventory-fixture
  disable-control-panel: true
  disable-auto-update-panel: true
oauth:
  auth-dir: /tmp/fixture-auth
YAML
  docker run --pull never -d --name "$app" --network none \
    -v "$fixture_dir/config.yaml:/CLIProxyAPI/config.yaml" \
    -v "$fixture_dir/probe:/tmp/inventory-probe:ro" "$image" >/dev/null

else
  docker network create --internal "$network" >/dev/null
  docker run --pull never -d --name "$db" --network "$network" --network-alias db \
    --tmpfs /var/lib/postgresql -e POSTGRES_USER=fixture -e POSTGRES_DB=fixture -e POSTGRES_PASSWORD=fixtures-only postgres:18-alpine >/dev/null
  docker run --pull never -d --name "$redis" --network "$network" --network-alias redis --tmpfs /data redis:8-alpine >/dev/null
  attempt=0
  while ! docker exec "$db" pg_isready -h 127.0.0.1 -U fixture -d fixture >/dev/null 2>&1; do
    attempt=$((attempt+1))
    [ "$attempt" -lt 60 ] || { echo "fixture database did not start" >&2; exit 1; }
    sleep 1
  done
  docker run --pull never -d --name "$app" --network "$network" --tmpfs /app/data \
    -v "$fixture_dir/probe:/tmp/inventory-probe:ro" \
    -e AUTO_SETUP=true -e SERVER_HOST=127.0.0.1 -e SERVER_PORT=8080 -e DATABASE_HOST=db -e DATABASE_PORT=5432 \
    -e DATABASE_USER=fixture -e DATABASE_PASSWORD=fixtures-only -e DATABASE_DBNAME=fixture -e DATABASE_SSLMODE=disable \
    -e REDIS_HOST=redis -e REDIS_PORT=6379 -e ADMIN_EMAIL=admin@example.test -e ADMIN_PASSWORD=disposable-fixture-only "$image" >/dev/null

fi
docker exec -e TOSUB2_ISOLATED_INVENTORY_TARGET="$target" "$app" /tmp/inventory-probe \
  -test.run '^TestIsolatedReleaseReady$' -test.timeout 65s
if [ "$target" = sub2api ]; then
  # Fresh fixture database. The 2.24.3 key store contains only the hash.
  docker exec "$db" psql -v ON_ERROR_STOP=1 -U fixture -d fixture -qc \
    "INSERT INTO scoped_admin_api_keys (id, name, key_prefix, key_hash, policy, created_by)
     SELECT repeat('a',24), 'loopback fixture', 'adm_sc_' || repeat('a',24),
            encode(sha256(convert_to('adm_sc_' || repeat('a',24) || '_' || repeat('b',64), 'UTF8')), 'hex'),
            '{\"global_permissions\":[\"ops.read\"],\"rules\":[{\"permissions\":[\"accounts.read\",\"accounts.create\",\"accounts.credentials\",\"accounts.schedule\",\"accounts.network\"],\"all_groups\":true,\"include_ungrouped\":true,\"account_types\":[\"oauth\"],\"platforms\":[\"openai\"]}]}'::jsonb, id
     FROM users WHERE email='admin@example.test' AND role='admin'"
fi
docker exec -e TOSUB2_ISOLATED_INVENTORY_TARGET="$target" "$app" /tmp/inventory-probe \
  -test.v -test.run '^TestIsolatedReleaseFixture$' -test.timeout 90s
