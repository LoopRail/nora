#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."

usage() {
  echo "Usage: $0 [--dev | --prod]"
  echo "  --dev    Run with Air live-reload (foreground)"
  echo "  --prod   Run production build (detached)"
  exit 1
}

MODE=""
for arg in "$@"; do
  case "$arg" in
    --dev)  MODE="dev" ;;
    --prod) MODE="prod" ;;
    *)      usage ;;
  esac
done

[ -z "$MODE" ] && usage

if [ "$MODE" = "dev" ]; then
  docker compose --profile dev up --build
else
  docker compose up --build -d
fi
