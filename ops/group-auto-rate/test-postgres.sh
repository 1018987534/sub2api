#!/usr/bin/env bash
# Creates and removes a disposable local PostgreSQL cluster; never uses a business DB.
set -euo pipefail
task_repo_root=$(cd "$(dirname "$0")/../.." && pwd)
task_pg_bin=${GROUP_AUTO_RATE_PG_BIN:-}
if [ -z "$task_pg_bin" ] && command -v initdb >/dev/null 2>&1; then
  task_pg_bin=$(dirname "$(command -v initdb)")
fi
if [ -z "$task_pg_bin" ]; then
  echo 'Set GROUP_AUTO_RATE_PG_BIN to a local PostgreSQL tools directory.' >&2
  exit 1
fi
for task_tool in initdb pg_ctl createdb; do test -x "$task_pg_bin/$task_tool"; done
# macOS TMPDIR plus this fixture name can exceed the 103-byte Unix socket limit.
task_pg_dir=$(mktemp -d "/tmp/sub2api-auto-rate.XXXXXX")
task_pg_user=$(id -un)
cleanup() {
  "$task_pg_bin/pg_ctl" -D "$task_pg_dir/data" -m fast stop >/dev/null 2>&1 || true
  rm -rf "$task_pg_dir"
}
trap cleanup EXIT
mkdir "$task_pg_dir/socket"
"$task_pg_bin/initdb" -D "$task_pg_dir/data" -U "$task_pg_user" --no-locale --auth-local=trust --auth-host=reject >"$task_pg_dir/init.log" 2>&1
if ! "$task_pg_bin/pg_ctl" -D "$task_pg_dir/data" -l "$task_pg_dir/server.log" -o "-h '' -k '$task_pg_dir/socket' -p 55486" start; then
  cat "$task_pg_dir/server.log" >&2
  exit 1
fi
"$task_pg_bin/createdb" -h "$task_pg_dir/socket" -p 55486 -U "$task_pg_user" sub2api_group_auto_rate_test
cd "$task_repo_root/backend"
export SUB2API_GROUP_AUTO_RATE_TEST_DSN="host=$task_pg_dir/socket port=55486 user=$task_pg_user dbname=sub2api_group_auto_rate_test sslmode=disable"
go test ./internal/repository -run '^TestGroupAutoRatePostgres$' -count=1 -v
