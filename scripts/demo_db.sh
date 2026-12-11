#!/usr/bin/env bash
# Builds .work/demo-db from the acceptance battery: the database the lusql MCP server
# in .mcp.json serves to interactive sessions. Pipeline agents never see .mcp.json
# (orchestrator.py sets strict_mcp_config); the verifier gets its own fresh database.
set -euo pipefail
cd "$(dirname "$0")/.."
db=.work/demo-db
if [ -e "$db" ]; then
  echo "$db already exists; delete it first to rebuild it" >&2
  exit 1
fi
mkdir -p .work
go run ./cmd/lusql -data "$db" < acceptance/battery.sql > /dev/null
echo "built $db"
