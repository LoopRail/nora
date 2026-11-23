# nora

Multi-chain USDC deposit indexer. Monitors EVM (Base, Arbitrum) and SVM (Solana) chains for ERC-20/SPL token transfers to watched addresses.

## Architecture

```
nora
├── cmd/nora/          # CLI entrypoint (indexer, api)
├── internal/
│   ├── application/   # Chain indexer orchestration, confirmation tracker
│   ├── blockchain/    # EVM + SVM listeners
│   ├── config/        # YAML config with env vars, includes, conditionals
│   ├── domain/        # Transfer events, addresses, tokens
│   ├── http/          # Health server with HTMX dashboard
│   └── persistence/   # Redis block store + address registry
├── pkg/
│   ├── grafana/       # Auto-generate per-chain dashboards via API
│   ├── logger/        # Structured slog with ANSI colors + JSON mode
│   ├── loki/          # Direct log push to Loki (no Promtail)
│   └── sentry/        # Error tracking
├── config/            # Chain configs, env files
├── docker/            # Dockerfiles (prod, dev, grafana)
└── scripts/           # Start/stop/logs scripts
```

## Chains

| Chain | Type | Network | Chain ID | Token |
|-------|------|---------|----------|-------|
| Base | EVM | Mainnet | 8453 | USDC |
| Arbitrum | EVM | Mainnet | 42161 | USDC |
| Celo | EVM | Mainnet | 42220 | USDC |
| Celo Sepolia | EVM | Testnet | 11142220 | USDC |
| Arc | EVM | Mainnet | 5042 | USDC |
| Arc Testnet | EVM | Testnet | 5042002 | USDC |
| Solana | SVM | Mainnet | 800000001 | USDC |
| Solana Devnet | SVM | Devnet | 800000000 | USDC |
| Stellar | Stellar | Public network | 800000101 | USDC |
| Stellar Testnet | Stellar | Testnet | 800000100 | USDC |

Chains are declared in `config/mainnet.yaml` and `config/testnet.yaml` and
validated when the config loads (`config.ValidateChains`), so a bad entry fails
startup with every problem listed.

### Chain IDs

EVM chains use their real EIP-155 id. Networks that have none (Solana, Stellar,
...) get a fixed synthetic id inside the reserved range **800000000-899999999**
(`internal/consts`). The registry rejects duplicate ids, EVM ids inside the
reserved range, and non-EVM ids outside it. Ids key Redis state (`watched:<id>`,
`chain:<id>`, `chain:<id>:pending`) and the status API.

Solana mainnet used to be `1`, which is Ethereum's id. On startup the indexer
renames that state to `800000001` (`persistence.MigrateChainID`). It only does
so when the new id is configured and `1` is not, never clobbers existing data,
and is safe to re-run.

### Per-chain notes

- **Arc**: USDC is the native gas token. A plain native send logs only from the
  system emitter (`0xffff...fffE`, 18 decimals), while an ERC-20 `transfer()`
  logs from both it and the ERC-20 interface (`0x3600...0000`, 6 decimals).
  Tokens can set `event_address` / `event_decimals`; the listener then tracks
  the emitter, scales amounts back to the token's decimals and counts each
  movement once. Finality is deterministic, so `confirmations: 1`.
- **Stellar**: `rpc.http` is a Horizon server and the token `address` is the
  USDC *issuer*. Deposits normally go to a shared account and are told apart
  by memo or muxed (`M...`) address, so the watched set holds the deposit
  accounts (`G...`) and each event carries a `memo` (the muxed id if present,
  otherwise the transaction memo). Ledgers are final once closed, so events are
  published as `confirmed` directly. Only classic `payment` and path-payment
  operations are tracked; Soroban contract transfers are not.
- **Zero-value transfers** are ignored on EVM (address-poisoning noise).

## Quick Start

### Production

```bash
./scripts/start.sh --prod
```

### Development (hot reload with Air)

```bash
./scripts/start.sh --dev
```

### Stop

```bash
./scripts/stop.sh
```

### Logs

```bash
./scripts/logs.sh
```

## Configuration

Config lives in `config/config.dev.yaml`. Uses conditional includes:

```yaml
!env? .env.dev
env:
  network: testnet

chain: !if $network == "testnet" !include testnet.yaml else !include mainnet.yaml
```

Add a new chain by editing the relevant `testnet.yaml` or `mainnet.yaml`.

## Watched Addresses

Register deposit addresses in Redis:

```bash
# EVM
docker compose exec redis redis-cli SADD watched:84532 "0xYOUR_ADDRESS"

# SVM
docker compose exec redis redis-cli SADD watched:800000000 "YOUR_SOLANA_ADDRESS"

# Stellar: the shared deposit ACCOUNT (G...); users are told apart by memo / muxed id
docker compose exec redis redis-cli SADD watched:800000100 "GYOUR_DEPOSIT_ACCOUNT"
```

## Dashboard

Visit `localhost:9090` for the HTMX status dashboard showing:
- Per-chain status (running / scanning / error / stopped)
- Head block vs indexed block
- Sync status (synced / X blocks behind)

## Services

| Service | Port | Description |
|---------|------|-------------|
| Indexer | 9090 | Health dashboard + metrics |
| Redis | 6380 | Block store + address registry |
| PostgreSQL | 5433 | (available for future use) |
| Loki | 3100 | Log aggregation |
| Grafana | 3000 | Dashboards + log viewer |

## Stack

- **Go 1.26** with clean architecture
- **go-ethereum** for EVM chains (WS subscription + polling fallback)
- **gagliardetto/solana-go** for SVM (RPC polling)
- **Redis** for persistence (last block, pending events, watched addresses)
- **Air** for dev hot reload
- **Grafana + Loki** for observability
- **Sentry** for error tracking
- **HTMX** for the status dashboard

## Development

```bash
# Build
go build -o nora ./cmd/nora

# Test
go test ./...

# Lint
golangci-lint run ./...
```
