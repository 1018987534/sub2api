#!/bin/bash
# Run acceptance against a disposable PostgreSQL instance; never a business DB.
set -euo pipefail
task_repo_root=$(cd "$(dirname "$0")/../.." && pwd)
if [ -n "${MODEL_SYNC_PG_BIN:-}" ]; then
  task_pg_bin="$MODEL_SYNC_PG_BIN"
elif command -v initdb >/dev/null 2>&1; then
  task_pg_bin=$(dirname "$(command -v initdb)")
else
  echo "Set MODEL_SYNC_PG_BIN to a PostgreSQL 18 tools directory." >&2
  exit 1
fi
for task_tool in initdb pg_ctl createdb; do
  test -x "$task_pg_bin/$task_tool"
done
task_pg_dir=$(mktemp -d "${TMPDIR:-/tmp}/sub2api-model-sync-pg.XXXXXX")
task_pg_user=$(id -un)
cleanup() {
  "$task_pg_bin/pg_ctl" -D "$task_pg_dir/data" -m fast stop >/dev/null 2>&1 || true
  rm -rf "$task_pg_dir"
}
trap cleanup EXIT
mkdir "$task_pg_dir/socket"
if ! "$task_pg_bin/initdb" -D "$task_pg_dir/data" -U "$task_pg_user" --no-locale --auth-local=trust --auth-host=reject >"$task_pg_dir/init.log" 2>&1; then
  cat "$task_pg_dir/init.log" >&2
  exit 1
fi
"$task_pg_bin/pg_ctl" -D "$task_pg_dir/data" -l "$task_pg_dir/server.log" -o "-h '' -k '$task_pg_dir/socket' -p 55487" start
"$task_pg_bin/createdb" -h "$task_pg_dir/socket" -p 55487 -U "$task_pg_user" sub2api_model_sync_test
cd "$task_repo_root/backend"
export SUB2API_MODEL_SYNC_TEST_DSN="host=$task_pg_dir/socket port=55487 user=$task_pg_user dbname=sub2api_model_sync_test sslmode=disable"
go test -p 1 ./internal/repository ./internal/handler/admin -run 'TestAccountModelSyncPostgres|TestStatelessModelFollowingPostgres|TestManualSupplierPostgres' -count=1 -v
