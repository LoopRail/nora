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

| Chain | Type | Network | Token |
|-------|------|---------|-------|
| Base | EVM | Mainnet (8453) | USDC |
| Arbitrum | EVM | Mainnet | USDC |
| Base Sepolia | EVM | Testnet (84532) | USDC |
| Solana | SVM | Mainnet | USDC |
| Solana Devnet | SVM | Devnet (800000000) | USDC |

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
