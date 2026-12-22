#!/usr/bin/env bash
# Runs the Go backend from the source on port 8080 (or PORT) with the data folder ./data and the settings of ./.env,
# as docker-compose does for the image.
#   scripts/dev-go.sh
#   scripts/dev-go.sh import-catalog --download
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
[ $# -gt 0 ] || set -- serve

# The program reads environment variables only: Docker passes .env on. DATA_DIR and FRONTEND_DIR are this checkout's.
args=()
[ -f "$root/.env" ] && args+=(--env-file "$root/.env")
args+=(-e DATA_DIR=/src/data -e FRONTEND_DIR=/src/frontend)
[ "$1" = serve ] && args+=(-p "127.0.0.1:${PORT:-8080}:8080")

# shellcheck disable=SC2086
GO_DIR=backend-go GO_DEV_ARGS="${args[*]}" exec "$root/scripts/go-dev.sh" go run ./cmd/brick-tidy "$@"
