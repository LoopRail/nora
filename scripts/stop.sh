#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."

docker compose --profile dev down 2>/dev/null || true
docker compose down 2>/dev/null || true
echo "all services stopped"
