#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
mkdir -p .bin
go build -o .bin/redlisten-mcp .
exec ./.bin/redlisten-mcp
