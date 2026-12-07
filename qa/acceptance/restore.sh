# Sourced by run.sh in a new Compose project, after its health checks.
pg() {
    "${compose[@]}" exec -T postgres "$@"
}
dataset() {
    pg psql -XAt -F '|' -v ON_ERROR_STOP=1 -U order_fill -d "$1" -c \
        "SELECT c.id,c.name,c.login_slug,c.matching_mode,u.id,u.login,u.role
         FROM companies c JOIN users u ON u.company_id=c.id ORDER BY c.id,u.id"
}
pg createdb -U order_fill edu_source
pg psql -Xq -v ON_ERROR_STOP=1 -U order_fill -d edu_source < qa/acceptance/identity-example.sql
dataset edu_source > "$result/before-backup.txt"
test "$(wc -l < "$result/before-backup.txt" | tr -d ' ')" = 1

pg pg_dump --no-owner --no-acl -U order_fill -d edu_source > "$result/identity-backup.sql"
pg psql -Xq -v ON_ERROR_STOP=1 -U order_fill -d edu_source -c \
    "UPDATE companies SET name='После создания копии' WHERE id='edu-company'"
pg createdb -U order_fill edu_restored
pg psql -Xq -v ON_ERROR_STOP=1 -U order_fill -d edu_restored < "$result/identity-backup.sql"
dataset edu_restored > "$result/after-restore.txt"
cmp "$result/before-backup.txt" "$result/after-restore.txt"
test "$(dataset edu_source)" != "$(dataset edu_restored)"

(
    restored_identity=
    restored_gateway=
    cleanup_restored_services() {
        if [[ -n $restored_gateway ]]; then docker rm -f "$restored_gateway" >/dev/null; fi
        if [[ -n $restored_identity ]]; then docker rm -f "$restored_identity" >/dev/null; fi
    }
    trap cleanup_restored_services EXIT
    identity_name="$project-restored-identity"
    gateway_name="$project-restored-gateway"
    restored_identity=$("${compose[@]}" run -d --no-deps --name "$identity_name" \
        -e DATABASE_URL=postgres://order_fill:order_fill@postgres:5432/edu_restored?sslmode=disable \
        identity-service)
    restored_gateway=$("${compose[@]}" run -d --no-deps --name "$gateway_name" -p 127.0.0.1::8080 \
        -e IDENTITY_GRPC_ADDR="$identity_name:9091" gateway-service)

    address=$(docker port "$gateway_name" 8080/tcp)
    curl --noproxy '*' --retry 20 --retry-delay 1 --retry-all-errors --fail --silent --show-error \
        "http://$address/api/v1/public/companies/edu-demo/login" > "$result/restored-api.json"
    node -e 'const fs=require("node:fs"); const data=JSON.parse(fs.readFileSync(process.argv[1]));
      if (data.name !== "Учебная компания" || data.login_slug !== "edu-demo") process.exit(1);' \
        "$result/restored-api.json"
)
echo "8 PASS: snapshot rows match after restore to edu_restored; gateway returned edu-demo and its original name."
