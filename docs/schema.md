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
| `derivation_schemes` | How addresses derive from the mnemonic (path template per network). One `is_current` scheme per network. Seeded: `v1-evm`, `v1-svm`. |
| `derivation_counters` | Next free index per scheme. Use `allocate_derivation_index(scheme)` inside the wallet-insert transaction: no duplicates, no gaps, stops at 2^31-1. |
| `wallets` | Deposit addresses. No secrets. `owner_ref` is the consuming system's opaque user id. One active wallet per owner per network. EVM addresses are lower-case. |
| `wallet_ledger_balances` | Which Blnk balance a wallet's deposits credit, per currency. Several wallets may share one balance. |
| `transfers` | Every token movement seen, and the durable queue for crediting the ledger. |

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

- One active wallet per owner per network (partial unique index).
- `owner_ref` is opaque text, not a foreign key: nora and the backend have separate databases.
- The derivation paths use an unhardened coin type, matching existing issued addresses.

## Tests

Schema tests run against a real Postgres started with podman or docker (first test that needs
one starts it), or the server in `NORA_TEST_DATABASE_URL`. They skip when neither exists and
under `-short`.
