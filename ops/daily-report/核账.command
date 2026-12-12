#!/bin/sh
set -eu
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
project_root=$(CDPATH= cd -- "$script_dir/../.." && pwd)
if command -v git >/dev/null 2>&1; then
  common_dir=$(git -C "$script_dir" rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || common_dir=
  case "$common_dir" in */.git) project_root=${common_dir%/.git};; esac
fi
project_root=${SUB2API_REPORT_PROJECT_ROOT:-$project_root}
export VAULT_DIRECT_NETWORK=${VAULT_DIRECT_NETWORK:-inherit}
exec python3 -B "$script_dir/audit.py" --project-root "$project_root" --cutoff-hour 20 --skip-business "$@"
