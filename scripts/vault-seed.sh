#!/usr/bin/env bash
# Store the master wallet's private key in Vault (KV v2).
#
#   scripts/vault-seed.sh --generate     # dev only: create a random key and store it
#   scripts/vault-seed.sh                # prompt for the key (input hidden)
#   echo "$KEY" | scripts/vault-seed.sh # or pipe it in
#
# The key is never passed as a command-line argument (those show up in `ps` and
# shell history) and is never printed. The request body is sent on stdin.
#
# Environment (same names as the nora config):
#   VAULT_ADDRESS (default http://localhost:8200)   VAULT_TOKEN (required)
#   VAULT_MOUNT (default secret)                    VAULT_NAMESPACE (optional)
#   MASTER_WALLET_SECRET_PATH (default nora/master-wallet)
#   MASTER_WALLET_PRIVATE_KEY_FIELD (default private_key)
set -euo pipefail

ADDR="${VAULT_ADDRESS:-http://localhost:8200}"
TOKEN="${VAULT_TOKEN:?set VAULT_TOKEN}"
MOUNT="${VAULT_MOUNT:-secret}"
SECRET_PATH="${MASTER_WALLET_SECRET_PATH:-nora/master-wallet}"
FIELD="${MASTER_WALLET_PRIVATE_KEY_FIELD:-private_key}"

for tool in curl python3; do
  command -v "$tool" >/dev/null || { echo "$tool is required" >&2; exit 1; }
done

if [ "${1:-}" = "--generate" ]; then
  command -v openssl >/dev/null || { echo "openssl is required for --generate" >&2; exit 1; }
  KEY="$(openssl rand -hex 32)"
  echo "generated a random dev key (not shown). Never use --generate for real funds." >&2
elif [ -t 0 ]; then
  read -r -s -p "master wallet private key (hex): " KEY
  echo >&2
else
  read -r KEY
fi

KEY="${KEY#0x}"
if ! [[ "$KEY" =~ ^[0-9a-fA-F]{64}$ ]]; then
  echo "expected a 64-character hex private key" >&2
  exit 1
fi

HEADERS=(-H "X-Vault-Token: $TOKEN")
[ -n "${VAULT_NAMESPACE:-}" ] && HEADERS+=(-H "X-Vault-Namespace: $VAULT_NAMESPACE")

# Build the JSON body with python so the key never touches argv, and pipe it to curl.
status=$(KEY="$KEY" FIELD="$FIELD" python3 -c \
  'import json,os; print(json.dumps({"data": {os.environ["FIELD"]: os.environ["KEY"]}}))' \
  | curl -sS -o /dev/null -w '%{http_code}' "${HEADERS[@]}" \
      -X POST --data @- "$ADDR/v1/$MOUNT/data/$SECRET_PATH")

unset KEY
if [ "$status" != "200" ] && [ "$status" != "204" ]; then
  echo "vault returned HTTP $status writing $MOUNT/$SECRET_PATH" >&2
  exit 1
fi
echo "stored $FIELD at $MOUNT/$SECRET_PATH on $ADDR" >&2
