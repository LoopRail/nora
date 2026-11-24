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

RPC URLs can also reference secrets, e.g. `http: "https://rpc.example/v2/vault:rpc/base#key"`
(`vault:path#field`, or shorthand `vault:secret/field`; field defaults to `value`).

### Reusing the vault package in another repo

`pkg/vault` imports nothing from nora. Embed its config in yours, accept the
small `Reader` interface, and use `vaulttest.NewMemory` (test-only) in tests:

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

`wallet.HD` derives deposit addresses with an *unhardened* coin type
(`m/44'/60/0'/0/N`, and `501` unhardened for Solana), unlike the hardened
`m/44'/60'/0'/0/N` that MetaMask, Ledger and Phantom use. The same mnemonic
therefore gives different addresses there. This is pinned by
`TestHDDerivation_PinnedCurrentAddresses`; do not change the path without a
migration, or already-issued deposit addresses stop being derivable.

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
- **Existing environment variables win** by default, so CI and compose
  overrides keep working. Set `INFISICAL_OVERRIDE_ENV=true` for the CLI's
  behaviour (Infisical wins). Shell-critical names (`PATH`, `HOME`, `USER`,
  `SHELL`, `XDG_*`, `LC_*`, ...) are never touched, and secret names that
  aren't valid variable names are skipped and reported by name.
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
