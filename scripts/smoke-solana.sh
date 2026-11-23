#!/usr/bin/env bash
# Smoke-test the Solana indexer against a real RPC and a throwaway Redis.
#
#   scripts/smoke-solana.sh <wallet-address> [mint]
#
# Defaults to Solana devnet + Circle's devnet USDC mint. Get devnet USDC at
# https://faucet.circle.com (select Solana Devnet, paste the wallet), then watch
# the deposit appear as pending and flip to confirmed once finalized.
#
# Environment overrides:
#   SOLANA_RPC_HTTP  (default https://api.devnet.solana.com; use a Helius URL to avoid rate limits)
#   SOLANA_RPC_WSS   (default wss://api.devnet.solana.com; set empty for poll mode)
#   REDIS_PORT       (default 6391)
#   SMOKE_SECONDS    how long to run (default 180)
set -euo pipefail
cd "$(dirname "$0")/.."

WALLET="${1:?usage: $0 <wallet-address> [mint]}"
MINT="${2:-4zMMC9srt5Ri5X14GAgXhaHii3GnPAEERYPJgZJDncDU}"
HTTP="${SOLANA_RPC_HTTP:-https://api.devnet.solana.com}"
WSS="${SOLANA_RPC_WSS-wss://api.devnet.solana.com}"
PORT="${REDIS_PORT:-6391}"
SECONDS_TO_RUN="${SMOKE_SECONDS:-180}"
CHAIN_ID=800000000

command -v redis-server >/dev/null || { echo "redis-server not found"; exit 1; }

WORK="$(mktemp -d)"
cleanup() {
  [ -n "${NORA_PID:-}" ] && kill -TERM "$NORA_PID" 2>/dev/null && wait "$NORA_PID" 2>/dev/null || true
  [ -n "${REDIS_PID:-}" ] && kill "$REDIS_PID" 2>/dev/null || true
  rm -rf "$WORK"
}
trap cleanup EXIT

redis-server --port "$PORT" --save "" --appendonly no >"$WORK/redis.log" 2>&1 &
REDIS_PID=$!
for _ in $(seq 20); do redis-cli -p "$PORT" ping >/dev/null 2>&1 && break; sleep 0.2; done

WSS_LINE=""
[ -n "$WSS" ] && WSS_LINE="      wss: \"$WSS\""
cat >"$WORK/config.yaml" <<YAML
env: {environment: dev, network: testnet}
server: {port: 8080, host: 127.0.0.1}
chain:
  solana_smoke:
    chain_id: $CHAIN_ID
    network_type: svm
    rpc:
      http: "$HTTP"
$WSS_LINE
    confirmations: 32
    tokens:
      - {symbol: USDC, address: "$MINT", decimals: 6}
indexer: {health_addr: "127.0.0.1:19091", log_level: info, log_json: false}
storage:
  redis: {redis_addr: "127.0.0.1:$PORT"}
  database: {database_host: localhost, database_port: 5432, database_name: n, database_user: n, database_password: n}
YAML

redis-cli -p "$PORT" sadd "watched:$CHAIN_ID" "$WALLET" >/dev/null

go build -o "$WORK/nora" ./cmd/nora
"$WORK/nora" indexer -c "$WORK/config.yaml" >"$WORK/nora.log" 2>&1 &
NORA_PID=$!

echo "watching $WALLET on $HTTP (${SECONDS_TO_RUN}s). Send devnet USDC to it now."
echo "status:  curl -s localhost:19091/api/status"
end=$((SECONDS + SECONDS_TO_RUN))
while [ $SECONDS -lt $end ]; do
  kill -0 "$NORA_PID" 2>/dev/null || { echo "indexer exited early:"; tail -20 "$WORK/nora.log"; exit 1; }
  pending=$(redis-cli -p "$PORT" hlen "chain:$CHAIN_ID:pending")
  slot=$(redis-cli -p "$PORT" hget "chain:$CHAIN_ID" last_block)
  printf '\r[%3ds] cursor=%s pending=%s  ' "$((SECONDS_TO_RUN - (end - SECONDS)))" "${slot:-?}" "$pending"
  sleep 2
done
echo
echo "--- transfers seen:"
grep -E "transfer (detected|confirmed)" "$WORK/nora.log" | sed 's/\x1b\[[0-9;]*m//g' || echo "(none)"
