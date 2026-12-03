# Database schema

Postgres 17 holds what must never be lost: wallets, how they were derived, and every
transfer the indexer has seen. Redis keeps only hot indexer state (cursors, the watch list).

Migrations are forward-only SQL files in `internal/infrastructure/postgres/migrations/`,
embedded in the binary and applied with:

    nora db migrate           # apply pending migrations (safe to run concurrently)
    nora db status [--check]  # show state; --check exits non-zero if any are pending

An applied migration must never be edited (its checksum is verified); add a new one instead.
A binary older than the database refuses to run.

## Tables

| Table | Purpose |
|---|---|
| `derivation_schemes` | How addresses derive from a master's secret (path template per network). Seeded: `v1-evm`, `v1-svm`. One `is_current` scheme per network (used for new masters). |
| `master_wallets` | A project's root for a whole network, with its **own key** (`secret_ref`, a pointer into the vault, never the secret) and index counter. One live master per `(project_ref, network_type, purpose)`; purpose is `custody`, `treasury` or `settlement`. |
| `master_chains` | The chains a master is active on. An EVM master lists many; disabling a chain keeps its history. |
| `wallets` | Child wallets derived from one master. A person can have many. `kind` is `permanent` or `temporary`; `purpose` is `deposit`, `settlement` or `sweep`. No secrets. |
| `wallet_ledger_balances` | Which Blnk balance a wallet's deposits credit, per currency. Several wallets may share one balance. |
| `transfers` | Every token movement seen, and the durable queue for crediting the ledger. |

## Wallets and chains

```
project ─> master_wallets ──< master_chains   (chains it is active on)
            own key, per network
            custody | treasury | settlement
               └──< wallets ──< transfers     (a transfer's chain must be one of the master's)
                    permanent (owner required)
                    temporary (expires_at)
                      purpose: deposit | settlement | sweep
```

- **An EVM address is the same on every EVM chain.** One key controls it everywhere, so a master is
  not tied to one chain: it lists the chains it is active on in `master_chains`, a child's address is
  one wallet, and a deposit on **any** of those chains credits it. A transfer on a chain the master is
  not active on is refused.
- **Projects are isolated by having different masters**, each with its own secret. Two masters can
  never point at the same `secret_ref`, so addresses are never shared by accident.
- A child's key is re-derived from `(master secret, derivation_index)`; the database only stores
  addresses and indexes. An address is unique per network.
- Index allocation (`allocate_derivation_index(master_id)`) runs inside the wallet-insert
  transaction: no duplicates, no gaps, stops at 2^31-1, refuses retired masters.
- Temporary wallets must have an `expires_at`; permanent ones never do. Settlement and sweep
  wallets are always temporary and may belong to no user (`owner_ref` null); deposit wallets
  always have an owner.
- Retiring a master frees its slot, so a replacement (key rotation) can be created.
- Solana and Stellar have one chain each, so their masters have one row in `master_chains`.

## Transfers

- Identity is `(chain_id, tx_hash, log_index)`; inserting it again is a no-op
  (`ON CONFLICT DO NOTHING`), so live, gap-fill and restart can all report it.
- `amount` is `numeric(78,0)` in base units, exact for any uint256.
- Lifecycle: `pending -> confirmed | dropped`, and `dropped -> pending` if re-mined after a re-org.
  Confirmed is final.
- The chain's facts (parties, token, amount) can never be edited; a credited transfer's ledger
  record can never change. Enforced by a trigger, not by application code.
- Crediting queue: confirmed incoming transfers with `credited_at IS NULL`. Workers claim with
  `FOR UPDATE SKIP LOCKED`. `ledger_reference` is generated from the natural key and is the
  idempotency key sent to Blnk.

## Decisions worth revisiting

- `owner_ref` is opaque text, not a foreign key: nora and the backend have separate databases.
- The v1 derivation paths use an unhardened coin type, matching addresses already issued.
- Whether a master's address itself is stored (e.g. as a sweep destination) is not modelled yet.

## Tests

Schema tests run against a real Postgres started with podman or docker (first test that needs
one starts it), or the server in `NORA_TEST_DATABASE_URL`. They skip when neither exists and
under `-short`.

## Repositories

The application talks to Postgres through two ports (`internal/ports`), implemented in
`internal/infrastructure/postgres`: `WalletRepository` (`WalletStore`) and
`TransferRepository` (`TransferStore`). Errors are domain errors (`internal/domain/errors.go`),
matched with `errors.Is`.

- **Creating a wallet** allocates the index, calls your `AddressDeriver`, and inserts, in one
  transaction. The repository never sees a key; if the deriver or the insert fails, the index is
  handed back. EVM addresses are stored lower-case.
- **`Record` is idempotent.** Report the same transfer any number of times (live feed, gap fill,
  restart, concurrent workers): the first call creates it, the rest change nothing. It also
  promotes pending to confirmed, never the reverse, and brings a dropped transfer back to pending
  when it is seen again after a re-org. A report that contradicts the recorded one (different
  amount, recipient or token) is refused with `ErrTransferMismatch`.
- **Two refusals to watch for.** `ErrUnknownWallet` means the address is not ours.
  `ErrChainNotActive` means it is ours but its master is not active on that chain: something is
  watching a chain nobody enabled. Log it loudly; do not swallow it.
- **`CreditConfirmed`** hands confirmed, uncredited incoming transfers to a callback, oldest first.
  Workers can run in parallel (each transfer goes to one). The callback must send
  `Transfer.LedgerReference` to the ledger as its idempotency key, so a retry after a crash can
  never credit twice. It stops at the first failure and leaves that transfer to be retried.
- `WatchAddresses(chainID)` lists what to watch on a chain, for the indexer's address registry.

Custom tokens will build on this: `transfers` already stores the token contract and symbol, so
tracking another token needs configuration, not a schema change.

## API errors

Every API error has one JSON shape, so a client handles errors in one place:

```json
{"error": {"code": "not_found", "message": "master wallet 7f3a...", "request_id": "..."}}
```

`code` is stable (for programs), `message` is for people, `request_id` echoes `X-Request-Id`.
The mapping from domain errors lives in `internal/infrastructure/http/apierror.go`:

| Domain error | Status | Code |
|---|---|---|
| `ErrInvalid` | 400 | `invalid_request` |
| `ErrNotFound`, `ErrUnknownWallet` | 404 | `not_found`, `unknown_wallet` |
| `ErrAlreadyExists`, `ErrMasterRetired`, `ErrTransferFinal`, `ErrTransferDropped` | 409 | `already_exists`, `master_retired`, `transfer_final`, `transfer_dropped` |
| `ErrNoIndexAvailable`, `ErrTransferMismatch` | 409, logged as an alarm | `no_index_available`, `transfer_mismatch` |
| `ErrChainNotActive` | 500, logged as an alarm | `chain_not_active` |
| client cancelled / timed out | 499 / 504 | `request_cancelled` / `timeout` |
| anything else | 500, logged as an alarm | `internal` |

Only errors this service defines show their text. Anything else (a database or vault failure, a
panic) returns a generic message and is logged in full, because its text can name hosts, tables
or secrets. A test fails if a new domain error has no mapping.

## The indexer stores what it sees

With `indexer.store_transfers: true` (the default in staging and production; off in dev), `nora indexer`
records every transfer in Postgres through `TransferRecorder`:

- The token symbol comes from the chain's configured tokens. An address that is not one of our wallets
  is skipped quietly (`nora watch` can add such addresses). A transfer on a chain the wallet's master is
  not active on, or one that disagrees with what is stored, is reported as an error and not retried.
- Any other failure (the database is down) is retried with backoff, so a short outage loses nothing.
- At shutdown the processor keeps storing already-received events for up to 30 seconds.
- At start-up and every 5 minutes the registry is topped up from the wallets in the database.
- With it on, the indexer refuses to start if the database is unreachable or has pending migrations
  (run `nora db migrate`). With it off, transfers are only logged, as before.

## Crediting the ledger

A confirmed incoming transfer is credited to Blnk by `LedgerCrediter`, which runs inside `nora indexer`
every 5 seconds when `indexer.store_transfers` and `ledger.enabled` are both on (with the ledger off,
deposits are stored but not credited, and the indexer logs a warning).

- **Where it goes.** `wallet_ledger_balances` maps a wallet and currency to a Blnk balance id
  (`WalletRepository.SetLedgerBalance`). The backend creates the balance; nora is told where to credit.
  A deposit whose wallet has no balance yet waits, and does not hold up other wallets' deposits. A balance
  cannot be repointed once something has been credited to it.
- **What is sent.** One transaction from `ledger.deposit_source` (default `@world`) to the balance, for the
  exact base-unit amount at the token's precision (`10^decimals`), applied immediately (`skip_queue`),
  with the transfer's `ledger_reference` (`deposit:<chain>:<tx>:<log>`) as the idempotency key.
- **Safe to retry.** A transfer is marked credited only after Blnk accepted it. If the reply is lost, the next
  attempt gets a duplicate-reference answer and uses the transaction already there, so a user is never
  credited twice. A failure stops that pass, is logged and sent to Sentry, and is retried on the next tick.
- **Several workers** may run at once; each transfer goes to one of them.
