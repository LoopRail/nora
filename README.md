<h1 align="center">
  <img src="docs/assets/logo.svg" alt="nora" width="360">
</h1>

<p align="center">
  <b>Multi-chain USDC deposit indexer and wallet backend.</b>
</p>

Multi-chain USDC deposit indexer and wallet backend. It watches **EVM** (Base,
Arbitrum, Celo, Arc), **Solana** and **Stellar** for USDC transfers to your
addresses, tracks them from pending to confirmed, and is built around an
internal ledger ([Blnk](https://blnkfinance.com)) with secrets kept in
[HashiCorp Vault](https://www.vaultproject.io) or [Infisical](https://infisical.com).

## Contents

- [Quick start](#quick-start)
- [Commands](#commands)
- [How it works](#how-it-works)
- [Architecture](#architecture)
- [Chains](#chains)
- [Watched addresses](#watched-addresses)
- [Configuration](#configuration)
- [Secrets: Vault, Infisical and the master wallet](#secrets)
  - [Vault and the master wallet](#vault-and-the-master-wallet)
  - [Infisical (secrets as environment variables)](#infisical-secrets-as-environment-variables)
- [Ledger (Blnk)](#ledger-blnk)
- [Operations](#operations) (dashboard, services, observability)
- [Project layout](#project-layout)
- [Development](#development)

## Quick start

Everything runs in Docker, or directly with Go if you have Redis.

```bash
# Docker: production-style, detached
./scripts/start.sh --prod

# Docker: development with hot reload (Air)
./scripts/start.sh --dev

./scripts/logs.sh      # follow logs
./scripts/stop.sh      # stop everything
```

Without Docker (needs a Redis; set `REDIS_HOST` / `REDIS_PORT`):

```bash
go run ./cmd/nora watch add 800000000 YOUR_SOLANA_ADDRESS   # something to watch
go run ./cmd/nora indexer                                   # uses config/config.dev.yaml
```

The default config targets testnets and needs a `HELIUS_API_KEY` (Solana devnet
RPC): put it in `config/.env.dev` (gitignored) or export it. Open
<http://localhost:9090> for the status dashboard.

To try Solana against real devnet with a throwaway Redis:
`scripts/smoke-solana.sh <wallet-address>`, then send devnet USDC to that wallet
(<https://faucet.circle.com>).

## Commands

```
nora [command] [-c config.yaml] [--infisical]
```

| Command | What it does |
|---------|--------------|
| `nora indexer [--reset]` | Run the indexer for every configured chain plus the health server. `--reset` clears all chain state (cursors, pending events) and re-indexes from the current head. |
| `nora watch add <chain_id> <address>` | Start watching an address. The chain must be in the config and the address valid for its network (a typo is an error, not a silent no-op). |
| `nora watch list <chain_id>` | List watched addresses for a chain. |
| `nora watch rm <chain_id> <address>` | Stop watching an address. |
| `nora wallet address` | Read the master wallet from Vault and print its address (never the key). Needs no Redis. |
| `nora ledger check` | Verify the Blnk connection, API key and customer ledger. Needs no Redis. |
| `nora chains check [chain...]` | Verify every configured chain (or the named ones) against its **live network**: the RPC answers and is the right network, each token exists with the configured decimals, the WebSocket works. Exits non-zero on failure. Needs no Redis. |
| `nora api` | Not implemented yet. |

Global flags: `-c/--config` (default `config/config.dev.yaml`) and `--infisical`
(load secrets from Infisical first, see [below](#infisical-secrets-as-environment-variables)).
Commands that print data (`wallet address`, `ledger check`) write results to
stdout and logs to stderr, so they are safe to script.

## How it works

Each chain has a listener that finds transfers of the configured tokens to or
from a **watched address**. Detected transfers become a `TransferEvent`, first
as `pending`, then as `confirmed`.

| Chain type | Detection | Confirmation |
|------------|-----------|--------------|
| **EVM** | WebSocket log subscription limited to the token contracts, plus a gap fill (`eth_getLogs`) every 30s and on reconnect. Without a `wss` endpoint it polls every 12s. | After `confirmations` blocks; a re-org check compares the stored block hash and drops events whose block changed. |
| **Solana** | One WebSocket `logsSubscribe` per watched token account (kept in sync with the watch list), plus a signature scan every 30s that covers disconnects, missed messages and failed fetches. Without a `wss` endpoint it polls (every 400ms while addresses are watched). | A tracker checks `getSignatureStatuses` every 10s: finalized becomes confirmed; failed or vanished transactions are dropped. |
| **Stellar** | Polls Horizon payments for the watched deposit accounts about every 5s. | Immediate: a closed ledger is final. |

Things worth knowing:

- **State lives in Redis**, not in the process: `watched:<chain_id>` (set of
  addresses), `chain:<chain_id>` (the `last_block` cursor) and
  `chain:<chain_id>:pending` (events awaiting confirmation). A fresh listener
  starts at the current head; it does not backfill history.
- **Delivery is at-least-once.** After a restart the last scan window may be
  re-read, so consumers should de-duplicate on `tx_hash` + `log_index`.
- **Cursors only advance when everything in the cycle succeeded**, so a failed
  fetch is retried rather than skipped.
- **Events are published to an in-process channel.** Today a logging processor
  consumes them; recording them in the ledger is the next step.
- Amounts are integers in the token's smallest unit (USDC: 6 decimals; 7 on Stellar).

## Architecture

nora follows Clean Architecture: source dependencies point inward only.

```
cmd/nora  (composition root: wires everything together)
   │
   ├──> internal/infrastructure/*   adapters: Redis, HTTP, chain RPC, YAML config, Grafana, Sentry, wallet
   │            │
   ▼            ▼
internal/application   use cases (run a chain's listener)
   │
   ▼
internal/ports         interfaces the use cases and adapters meet at
   │
   ▼
internal/domain        Chain, TransferEvent, tokens, addresses, chain-registry rules
internal/consts
```

| Layer | May depend on |
|-------|---------------|
| `domain`, `consts` | `consts` only (plus two small address libraries) |
| `ports` | `domain` |
| `application` | `domain`, `ports`, `pkg` |
| `infrastructure/*` | `domain`, `ports`, `pkg`; **never** `application` or each other |
| `pkg/*` | other `pkg` only, so each can be lifted into another repo |
| `cmd` | everything (it is where adapters are chosen and combined) |

This is enforced, not just documented: `internal/archtest` reads the real import
graph and fails the build on a violation (for example the application layer
importing an adapter, `pkg` importing `internal`, or the domain pulling in a
Redis client). New packages must be assigned a layer there.

Where things go:

- **A new chain type** (say, Tron): add the network constant and its validation to
  `domain`, implement `ports.ChainListener` (and `ports.ConfirmationTracker` if
  it has pending states) in `infrastructure/blockchain`, and register it in
  `blockchain/factory.go`. Nothing in `application` changes.
- **A new store or sink** (Postgres, NATS, ...): implement the interface in
  `internal/ports` in a new `infrastructure/<name>` package and wire it in `cmd`.
- **A new command**: add a package `cmd/nora/internal/commands/<name>` that exposes
  `New(*app.App) *cobra.Command`, register it in `cmd/nora/internal/cli/cli.go`, and put its
  tests in `internal/e2e`. Commands never import each other or `cli`; shared start-up code
  lives in `app` (also enforced by `internal/archtest`). Mark a command with
  `app.SkipRedisAnnotation` if it must work without Redis.
- **Config** is only a YAML schema (`infrastructure/config`) that maps into plain
  domain types; nothing else depends on its shape.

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

Chains are declared in `config/mainnet.yaml` and `config/testnet.yaml` (which one
is used depends on `env.network`) and are validated when the config loads
(`domain.ValidateChains`), so a bad entry fails startup with every problem listed.
To add a chain, add an entry to the right file.

### Chain IDs

EVM chains use their real EIP-155 id. Networks that have none (Solana, Stellar,
...) get a fixed synthetic id inside the reserved range **800000000-899999999**
(`internal/consts`). The registry rejects duplicate ids, EVM ids inside the
reserved range, and non-EVM ids outside it. Ids key the Redis state and the
status API.

Solana mainnet used to be `1`, which is Ethereum's id. On startup the indexer
renames that state to `800000001` (`persistence.MigrateChainID`). It only does
so when the new id is configured and `1` is not, never clobbers existing data,
and is safe to re-run.

### Setting up and checking a chain

Run `nora chains check` after changing any chain's endpoints or tokens. It catches the
mistakes that otherwise show up as an indexer that quietly sees nothing:

```
$ nora chains check -c config/config.prod.yaml
base (evm, chain 8453)
  ok    chain id     8453
  ok    token USDC   0x8335..., 6 decimals
  WARN  websocket    none configured: the indexer will poll ...
solana (svm, chain 800000001)
  ok    cluster      genesis 5eykt4Us...
  ok    token USDC   EPjFWdd5..., 6 decimals
```

- **EVM**: the node's chain id matches the config, the token address has contract code and
  `decimals()` equals the configured decimals, and the WebSocket connects. For an event
  emitter (Arc) it confirms recent `Transfer` logs exist.
- **Solana**: the cluster's genesis hash matches the chain id (devnet and mainnet cannot be
  mixed up), the mint exists, is owned by the classic token program (Token-2022 is not
  supported) and has the configured decimals.
- **Stellar**: Horizon's network passphrase matches the chain id, and the asset exists for
  that issuer.

All ten shipped chains were verified against their real networks this way. What that found:
public Base and Arbitrum RPCs do **not** serve JSON-RPC WebSockets (the old config pointed
at URLs that answer 405/404, so those chains polled nothing; they are now configured to
poll), and Solana's public mainnet endpoint is rate limited and often blocked, so mainnet
now uses Helius like devnet (`HELIUS_API_KEY` is required for the prod config).

`chains check` also runs a tiny `eth_getLogs`, the one call an indexer cannot work without.
**Base's public RPC throttles it** (`request limit reached`), so use a provider URL for Base
in production. Celo, Arbitrum and Arc's public endpoints answer it fine.

If a WebSocket is configured but down, the indexer keeps scanning over HTTP while it
retries, so it costs latency, not missed deposits.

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
  otherwise the transaction memo). Only classic `payment` and path-payment
  operations are tracked; Soroban contract transfers are not.
- **Solana**: matching is done on each wallet's USDC *token account*, since SPL
  transfers reference token accounts rather than wallets. For a watched side,
  `from`/`to` in the event is the owner wallet.
- **EVM**: zero-value transfers are ignored (address-poisoning noise), as are
  transfers from tokens that are not configured.

## Watched addresses

```bash
go run ./cmd/nora watch add 84532 0xYOUR_ADDRESS               # EVM
go run ./cmd/nora watch add 800000000 YOUR_SOLANA_ADDRESS      # Solana
go run ./cmd/nora watch add 800000100 GYOUR_DEPOSIT_ACCOUNT    # Stellar: the shared deposit ACCOUNT (G...)
go run ./cmd/nora watch list 800000000
```

Under the hood this is a Redis set, so
`redis-cli SADD watched:<chain_id> <address>` works too. EVM addresses are stored
lower-cased; Solana and Stellar addresses are case-sensitive and stored as given.
Running listeners pick up changes without a restart (Solana within ~15s).

## Configuration

Config lives in `config/config.{dev,staging,prod}.yaml`. The files use `${VAR:-default}`
placeholders, an optional secrets file, and a conditional include that picks the
chain file by network:

```yaml
!env? .env.dev            # optional file of VAR=value lines, next to the config (gitignored)

env:
  environment: dev
  network: testnet        # testnet | mainnet

chain: !if $env.network == "testnet" !include testnet.yaml else !include mainnet.yaml
```

Sections: `env`, `server`, `chain`, `indexer`, `storage` (redis, database, vault),
`wallet`, `ledger`, `observability` (sentry, grafana, loki).

**Where a value comes from**, highest priority first:

1. `config/.env.<environment>` (e.g. `config/.env.dev`) — **this file overrides real
   environment variables**, so keep only machine-local values in it
2. the process environment (including anything loaded from [Infisical](#infisical-secrets-as-environment-variables))
3. the `${VAR:-default}` default in the YAML

(`${VAR:?}` makes a value mandatory.) Key variables:

| Area | Variables |
|------|-----------|
| Server / indexer | `SERVER_HOST`, `SERVER_PORT`, `INDEXER_HEALTH_ADDR` (`:9090`), `INDEXER_LOG_LEVEL` (`info`), `INDEXER_LOG_JSON` |
| Redis | `REDIS_HOST`, `REDIS_PORT`, `REDIS_EXTERNAL_ADDR` |
| Postgres | `DATABASE_HOST`, `DATABASE_PORT`, `DATABASE_NAME`, `DATABASE_USER`, `DATABASE_PASSWORD`, `DATABASE_EXTERNAL_ADDR` |
| Chain RPC | `HELIUS_API_KEY` (Solana devnet **and** mainnet: required) |
| Vault | `VAULT_ENABLED`, `VAULT_ADDRESS`, `VAULT_TOKEN`, `VAULT_MOUNT`, `VAULT_KV_VERSION`, `VAULT_NAMESPACE`, `VAULT_CACERT`, `VAULT_TIMEOUT_SECONDS`, `VAULT_ROLE_ID`, `VAULT_SECRET_ID`, `VAULT_APPROLE_MOUNT` |
| Master wallet | `MASTER_WALLET_SECRET_PATH`, `MASTER_WALLET_PRIVATE_KEY_FIELD`, `MASTER_WALLET_MNEMONIC_FIELD` |
| Ledger | `LEDGER_ENABLED`, `LEDGER_HOST`, `LEDGER_API_KEY`, `LEDGER_TIMEOUT_SECONDS`, `LEDGER_CUSTOMER_LEDGER_ID` |
| Observability | `SENTRY_ENABLED`, `SENTRY_DSN`, `SENTRY_ENVIRONMENT`, `SENTRY_TRACES_SAMPLE_RATE`, `GRAFANA_API_ENABLED`, `GRAFANA_URL`, `GRAFANA_API_KEY`, `LOKI_ENABLED`, `LOKI_URL` |
| Infisical | `INFISICAL_*`, read **before** the config (see [below](#infisical-secrets-as-environment-variables)) |

RPC URLs often embed API keys, so logs and validation errors show only
`scheme://host`.

<a id="secrets"></a>

## Vault and the master wallet

The master wallet's private key is never in the repo, the config or the image;
it is read from HashiCorp Vault at runtime. Nothing about the Vault is
hardcoded: you point nora at *your* Vault and tell it *where* the secret is.

```yaml
storage:
  vault:                       # any Vault (KV v1 or v2), env-substituted in config/*.yaml
    enabled: true
    address: https://vault.example.com:8200
    mount_path: secret         # secrets engine mount
    kv_version: 2
    namespace: ""              # Vault Enterprise / HCP
    ca_cert: ""                # PEM bundle for a private CA
    timeout_seconds: 10
    token: ...                 # EITHER a token ...
    approle: {role_id: ..., secret_id: ...}   # ... OR an AppRole (re-logs in when the token expires)

wallet:
  master:
    secret_path: nora/master-wallet   # relative to mount_path
    private_key_field: private_key    # field holding the hex key
    mnemonic_field: ""                # optional: also load an HD mnemonic from the same secret
```

These are all locations and settings, not secrets (the tokens come from the
environment: `VAULT_TOKEN`, `VAULT_ROLE_ID`, `VAULT_SECRET_ID`, ...).

```bash
docker compose --profile vault up -d vault   # local dev Vault (in-memory, root token dev-root-token)
export VAULT_ADDRESS=http://localhost:8200 VAULT_TOKEN=dev-root-token VAULT_ENABLED=true
./scripts/vault-seed.sh --generate           # or pipe a real key in; it is never put on argv
go run ./cmd/nora wallet address             # prints the pool wallet address, nothing else
```

`nora wallet address` is the quick check that Vault access and the secret's
location are right. It needs Vault but not Redis, prints only the address on
stdout (logs go to stderr), and never prints the key.

RPC URLs and the ledger API key can also reference secrets, e.g.
`http: "https://rpc.example/v2/vault:rpc/base#key"` (`vault:path#field`, or shorthand
`vault:secret/field`; the field defaults to `value`).

### Reusing the vault package in another repo

`pkg/vault` imports nothing from nora. Embed its config in yours, accept the
small `Reader` interface, and use `vaulttest.NewMemory` (a test-only fake) in tests:

```go
type Config struct {
    Vault vault.Config `yaml:"vault"` // same fields as above
}

client, err := vault.New(ctx, cfg.Vault)   // validates, logs in (AppRole), applies TLS/namespace/timeout
if err != nil { ... }

func loadDBPassword(ctx context.Context, r vault.Reader) (string, error) {
    return r.GetSecretValue(ctx, "app/db", "password")
}

// tests
r := vaulttest.NewMemory(map[string]map[string]any{"app/db": {"password": "hunter2"}}) // import ".../pkg/vault/vaulttest"
```

Errors are typed (`vault.ErrNotFound`, `vault.ErrKeyNotFound`) and never contain
secret values; `vault.Config` redacts its credentials when printed.
`vault.ResolveRefs(ctx, reader, "...vault:path#field...")` expands references in
any string.

### Heads-up: HD derivation path

Account indexes run from 0 to `wallet.MaxIndex` (2^31-1); `Derive` rejects anything
higher instead of silently producing an out-of-spec wallet.

`wallet.HD` derives deposit addresses with an *unhardened* coin type
(`m/44'/60/0'/0/N`, and `501` unhardened for Solana), unlike the hardened
`m/44'/60'/0'/0/N` that MetaMask, Ledger and Phantom use. The same mnemonic
therefore gives different addresses there. This is pinned by
`TestHDDerivation_PinnedCurrentAddresses`; do not change the path without a
migration, or already-issued deposit addresses stop being derivable.

## Infisical (secrets as environment variables)

If your secrets live in [Infisical](https://infisical.com), nora can load them
into the environment **before the config file is read**, so the `${VAR}`
placeholders in `config/*.yaml` (`LEDGER_API_KEY`, `HELIUS_API_KEY`,
`REDIS_HOST`, ...) are filled from Infisical, the same job `infisical run` does.

```bash
export INFISICAL_ENABLED=true            # or pass --infisical
export INFISICAL_PROJECT_ID=...
export INFISICAL_ENVIRONMENT=prod        # environment slug (default dev)
export INFISICAL_SECRET_PATH=/,/nora     # folders to load; later ones win (default /)
export INFISICAL_TOKEN=...               # a machine-identity access token ...
#   ... or Universal Auth:
# export INFISICAL_UNIVERSAL_AUTH_CLIENT_ID=... INFISICAL_UNIVERSAL_AUTH_CLIENT_SECRET=...
# export INFISICAL_DOMAIN=https://eu.infisical.com   # EU cloud or self-hosted (default https://app.infisical.com)
go run ./cmd/nora indexer
```

These settings come from the environment (or the flag), not the config file,
because the config hasn't been read yet; the names match the Infisical CLI.

- **Off unless enabled, and it fails closed.** If Infisical is enabled but
  unreachable, misconfigured or rejects the credentials, startup stops instead
  of running with missing secrets.
- **Existing environment variables win** over Infisical by default, so CI and
  compose overrides keep working. Set `INFISICAL_OVERRIDE_ENV=true` for the
  CLI's behaviour (Infisical wins). Note that a value in `config/.env.<env>`
  still beats both (see [Configuration](#configuration)). Shell-critical names
  (`PATH`, `HOME`, `USER`, `SHELL`, `XDG_*`, `LC_*`, ...) are never touched, and
  secret names that aren't valid variable names are skipped and reported by name.
- **Credentials are scrubbed**: the token and client secret are removed from the
  process environment right after login. Logs list counts and names, never values.
- A secret whose value is hidden from the identity is an error, not an empty variable.
- Secret references (`${OTHER}`) and imports are expanded by Infisical; folder
  secrets override imported ones.

`pkg/vault/infisical` also implements `vault.Reader` (a folder is a "secret", the
secret names are its fields), so it plugs into anything written for
`pkg/vault`, e.g. `vault.ResolveRefs`, and it is reusable in other repos:

```go
cfg := infisical.ConfigFromEnv(os.LookupEnv)       // or embed infisical.Config in your own config
c, err := infisical.New(ctx, cfg)                  // logs in (Universal Auth) and renews when the token expires
res, err := c.LoadEnv(ctx)                         // export as env vars; res lists NAMES only
v, err := c.GetSecretValue(ctx, "/nora", "LEDGER_API_KEY")
```

## Ledger (Blnk)

Nora uses [Blnk](https://blnkfinance.com) as its internal ledger. `pkg/blnk` is
a small Go client (it imports nothing from nora, so other repos can use it) and
the connection is configured in the `ledger:` section:

```yaml
ledger:
  enabled: true
  host: http://localhost:5001
  api_key: vault:nora/ledger#api_key   # or a plain value / env var; empty if Blnk is not in secure mode
  timeout_seconds: 30
  customer_ledger_id: ldg_...          # the ledger customer wallet balances live in
```

```bash
go run ./cmd/nora ledger check    # health -> API key accepted -> customer ledger exists
```

Using it from Go:

```go
client, err := cfg.OpenLedger()            // or blnk.New(blnk.Config{Host: ..., APIKey: ...})

usdc, _ := blnk.PrecisionForDecimals(6)    // 1_000_000
tx, err := client.Transactions.Record(ctx, blnk.RecordTransactionRequest{
    PreciseAmount: big.NewInt(2_500_000),  // 2.5 USDC in on-chain base units
    Precision:     usdc,
    Reference:     "deposit:base:0xabc...:0", // unique = the idempotency key
    Currency:      "USDC",
    Description:   "deposit",
    Source:        "@onchain",
    Destination:   userBalanceID,
})
if blnk.IsDuplicateReference(err) { /* already recorded: safe to treat as success */ }
```

Design notes:

- **Amounts are integers.** Use `precise_amount` (`*big.Int`, minor units) with
  `precision`; floating point is not exposed for amounts. With on-chain base
  units as `precise_amount`, ledger amounts equal chain amounts exactly.
- **Writes are never retried automatically** (a timed-out POST may have been
  applied). Reads are retried on network errors, 429 and 502-504. Use a unique
  `reference` per transaction, `Transactions.GetByReference` to find out what
  happened, and `blnk.IsDuplicateReference` to treat a re-send as success.
- Errors are `*blnk.Error` (status, code, message); use `IsNotFound`,
  `IsConflict`, `IsInsufficientFunds`, `IsUnauthorized`, ... They work against
  both the older `{"error": "..."}` bodies and the newer `error_detail.code`.
- Covered: ledgers, balances (incl. by `@indicator`), identities (incl.
  tokenize), transactions (record, bulk, get, by reference, list, refund,
  inflight commit/void), balance monitors (create/get), metadata and health.
  Not yet: search, snapshots, reconciliation, hooks and API-key management
  (their endpoints differ between Blnk versions; add them against your version).
- Blnk itself is not part of this repo's `docker-compose.yml` yet.

## Operations

### Dashboard

Visit `localhost:9090` for the HTMX status dashboard (it also serves `/health`,
`/api/status` as JSON and `/api/chains`):

- Per-chain status (running / scanning / error / stopped)
- Head block vs indexed block
- Sync status (synced / X blocks behind)

### Services (docker compose)

| Service | Host port | Description |
|---------|-----------|-------------|
| Indexer | 9090 | Health dashboard (`indexer-dev` on 9091 with `--profile dev`) |
| Redis | 6380 | Cursors, pending events, watched addresses |
| PostgreSQL | 5433 | Available for the wallet/ledger schema (not used by the indexer yet) |
| Loki | 3100 | Log aggregation |
| Grafana | 3002 | Dashboards + log viewer |
| Vault | 8200 | Dev-mode Vault, only with `--profile vault` (in-memory, local use only) |

### Observability

Logs are structured (`INDEXER_LOG_JSON=true` for JSON) and can be pushed straight
to Loki (`LOKI_ENABLED`, no Promtail needed). With Grafana enabled and an API key
set, a per-chain dashboard is generated on startup. Sentry is optional
(`SENTRY_ENABLED`, `SENTRY_DSN`).

## Project layout

```
nora
├── cmd/nora/                  # the CLI and composition root (this is where adapters are wired)
│   ├── main.go                #   starts the program
│   └── internal/
│       ├── cli/               #   assembles the command tree (the only place that lists commands)
│       ├── app/               #   what every command shares: config, Redis, start-up, secrets bootstrap
│       ├── commands/          #   one package per command, each exposing New(*app.App)
│       │   ├── indexer/       #     the long-running indexer (command, workers, state, observability)
│       │   ├── watch/  wallet/  ledger/  chains/  api/
│       └── e2e/               #   end-to-end tests that drive the real command tree
├── internal/
│   ├── domain/                # Chain, TransferEvent, tokens, addresses, Stellar strkeys, registry rules
│   ├── consts/                # Network types, reserved chain-id range, intervals
│   ├── ports/                 # Interfaces: ChainListener, ConfirmationTracker, Publisher, stores
│   ├── application/           # Use cases: ChainIndexer runs a chain's listener
│   ├── archtest/              # Test that enforces the layering above
│   └── infrastructure/        # Adapters; independent of each other
│       ├── blockchain/        #   EVM, Solana, Stellar listeners + confirmation trackers + factory
│       ├── config/            #   YAML schema, env/Vault resolution, mapping to domain types
│       ├── grafana/           #   Per-chain dashboard generator
│       ├── http/              #   Health server + HTMX dashboard
│       ├── persistence/       #   Redis block store, address registry, chain-id migration
│       ├── pubsub/            #   In-process event channel
│       ├── sentry/            #   Error tracking
│       └── wallet/            #   HD derivation, signing, master wallet loading
├── pkg/                       # Reusable in other repos: import nothing from nora's internal/
│   ├── blnk/                  #   Blnk ledger client
│   ├── vault/                 #   HashiCorp Vault client + reference resolver
│   │   ├── infisical/         #     Infisical client + env loader (same Reader interface)
│   │   └── vaulttest/         #     in-memory fake, for tests only
│   ├── logger/                #   slog with colours + JSON mode
│   └── loki/                  #   Direct log push to Loki
├── config/                    # Chain and environment configs
├── docs/assets/               # Logo (logo.svg, logo-mark.svg)
├── docker/                    # Dockerfiles (prod, dev, grafana)
└── scripts/                   # start/stop/logs, smoke-solana.sh, vault-seed.sh
```

## Development

Go 1.26. Main libraries: go-ethereum (EVM), gagliardetto/solana-go (Solana),
go-redis, cobra, the HashiCorp Vault API client, Air (dev hot reload).

```bash
go build -o nora ./cmd/nora      # build
go test ./...                    # test (add -race)
go vet ./...
golangci-lint run ./...          # lint (if installed)
```

`go test ./...` includes `internal/archtest`, which fails if a change breaks the
layering rules in [Architecture](#architecture). Redis is simulated with
miniredis, and Blnk, Vault, Infisical and the Solana/Stellar nodes are replaced by
in-process HTTP/WebSocket fakes. The end-to-end tests in `cmd/nora/internal/e2e` run the real
command tree against them.

### Real-chain tests (EVM)

The EVM indexer is also tested against a **real chain**: [Anvil](https://getfoundry.sh)
(Foundry) runs a local EVM node, a real ERC-20 is deployed, real signed
transactions are sent, and the actual listener, confirmation tracker and Redis
stores react to them. Scenarios (each in WebSocket and poll mode where relevant):

- a deposit is detected with exactly the data the chain recorded, held as pending,
  and confirmed only at the configured depth; outgoing transfers are reported too
- counterfeit tokens, zero-value transfers and transfers between unwatched
  addresses are ignored; addresses match in any letter case
- several transfers in one transaction, `approve` + `transferFrom` deposits
- restart catch-up (no duplicates), no history replay on first start, a gap of
  thousands of blocks, adding and removing watched addresses while running
- a **re-org**: a deposit the chain later forgets is dropped and never confirmed
- Arc-style system emitters (18-decimal logs, no double counting)
- HD-derived deposit addresses: found when deposited to, and the derived key
  really controls the address. Also dozens of index-derived accounts at once
  (low, large and the very last valid index): each deposit is credited to exactly
  its own account, unwatched sibling indexes stay silent, and accounts created
  while the indexer is running are picked up without a restart
- the whole `nora indexer` command with production timings

Beyond local chains, **live tests** replay *real* transfers from the public networks through
the actual listeners and trackers and compare against an independent read of the same data
(Arc, Celo, Base and Arbitrum token logs including Arc's 18-decimal emitter, real Solana devnet
USDC transfers including `getSignatureStatuses` confirmation, real Stellar testnet payments).
They are read-only and off by default:

```bash
NORA_LIVE=1 go test ./cmd/nora/internal/e2e -run TestLive -v     # or: make test-live (needs internet and HELIUS_API_KEY)
```

The EVM real-chain tests need `anvil` on `PATH` (or `~/.foundry/bin`, or `$NORA_ANVIL`) and skip
themselves when it is missing or with `go test -short`. The contracts are in
`cmd/nora/internal/e2e/testdata/contracts` (compiled output is committed, so no `solc` is needed).
Solana and Stellar have no equivalent local node here, so they rely on the
fake-RPC tests plus `scripts/smoke-solana.sh` against devnet.

Conventions used throughout: errors and logs never contain secret values, secrets
and amounts are handled as typed values (`*big.Int` for money), and anything that
can be retried safely is, while anything that might have been applied (ledger
writes) is not.
