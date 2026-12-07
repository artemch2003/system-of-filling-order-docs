#!/usr/bin/env bash
# Start a fresh teaching stack with its own local ports, network and volumes.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
project="of-acceptance-$(date +%Y%m%d%H%M%S)-$$"
result="$root/test-output/$project"
mkdir -p "$result"
exec > >(tee "$result/run.log") 2>&1
echo "Compose project: $project"
echo "Evidence: $result"

# Pass the committed local configuration to Compose, without inheriting a
# developer's production DSNs, credentials or Docker target from their shell.
export ACCEPTANCE_WEBHOOK_TOKEN="$(node -p "require('node:crypto').randomBytes(32).toString('hex')")"
context=$(docker context show)
endpoint=$(docker context inspect "$context" --format '{{.Endpoints.docker.Host}}')
case "$endpoint" in
    unix://*|npipe://*) ;;
    *) echo "This test connects to loopback ports and requires a local Docker Engine."; exit 2 ;;
esac
export DOCKER_CONTEXT="$context"
unset DOCKER_HOST
compose=(env -i "DOCKER_CONFIG=${DOCKER_CONFIG:-$HOME/.docker}" "INBOUND_WEBHOOK_TOKEN=$ACCEPTANCE_WEBHOOK_TOKEN" "PATH=$PATH" "HOME=$HOME" "ACCEPTANCE_UI_PORT=${ACCEPTANCE_UI_PORT:-43289}"
    docker --context "$context" compose
    --env-file "$root/.env.example" -p "$project"
    -f "$root/backend/deploy/docker-compose.yml" -f "$root/qa/acceptance/compose.yml")
if [[ -n ${ACCEPTANCE_SUBNET:-} ]]; then
    # Override only on hosts whose automatic Docker network pools are exhausted.
    [[ $ACCEPTANCE_SUBNET =~ ^[0-9.]+/[0-9]+$ ]] || { echo "Invalid ACCEPTANCE_SUBNET"; exit 2; }
    printf 'networks:\n  default:\n    ipam:\n      config:\n        - subnet: %s\n' "$ACCEPTANCE_SUBNET" > "$result/network.yml"
    compose+=(-f "$result/network.yml")
fi
trap '"${compose[@]}" down -v --remove-orphans --rmi local' EXIT
"${compose[@]}" up -d --build --wait --wait-timeout 240

"${compose[@]}" exec -T postgres psql -X -v ON_ERROR_STOP=1 -U order_fill -d order_fill -c 'SHOW server_version'
"${compose[@]}" exec -T postgres psql -X -v ON_ERROR_STOP=1 -U order_fill -d order_fill < qa/acceptance/identity-constraints.sql
address=$("${compose[@]}" port inbound-postgres 5432)
(
    cd backend/services/inbound-service
    export INBOUND_TEST_DATABASE_URL="postgres://order_fill_inbound:order_fill_inbound@$address/order_fill_inbound?sslmode=disable"
    GOWORK=off go test -count=1 -v ./internal/storage/postgres -run '^TestInboundDatabaseChecklist$'
)
"${compose[@]}" exec -T inbound-postgres psql -X -v ON_ERROR_STOP=1 -U order_fill_inbound -d order_fill_inbound \
    < qa/acceptance/index-plan.sql | tee "$result/index-plan.txt"

# Both helper databases and both short-lived API containers belong to this fresh project.
# The restore check uses the same Compose command and isolated network.
source qa/acceptance/restore.sh
node frontend/e2e/educational-acceptance.mjs --project "$project"
echo "Acceptance checks passed. Evidence: $result"
