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
| `derivation_schemes` | How addresses derive from a key's secret (path template per network). Seeded: `v1-evm`, `v1-svm`. One `is_current` scheme per network (used for new keys). |
| `wallet_keys` | One secret (`secret_ref`, a pointer into the vault, never the secret) plus the index counter. `scope` is `shared` or `isolated` (see below). Belongs to a project and a purpose. |
| `master_wallets` | A project's root on **one chain**, derived from a key. One live master per `(project_ref, chain_id, purpose)`; purpose is `custody`, `treasury` or `settlement`. |
| `wallets` | Children derived from exactly one master; they live on that master's chain. A person can have many. `kind` is `permanent` or `temporary`; `purpose` is `deposit`, `settlement` or `sweep`. No secrets. |
| `wallet_ledger_balances` | Which Blnk balance a wallet's deposits credit, per currency. Several wallets may share one balance. |
| `transfers` | Every token movement seen, and the durable queue for crediting the ledger. |

## Keys: same address across chains, or distinct

Whether a person has the same address on every chain is a choice made per key.

| `scope` | A key serves | Result |
|---|---|---|
| `shared` | several chains of one project and purpose (say Base, Celo, Arbitrum) | index N is the **same address on every chain**; a person keeps one address everywhere |
| `isolated` | exactly one chain | each chain has its own key, so addresses are **distinct** per chain |

- Enforced by the database: an isolated key can have only one master; a master must agree with
  its key on project, purpose, network and scope; two keys cannot point at the same secret.
- Under a shared key, allocate an index **once** (`allocate_derivation_index(key_id)`) and create
  the person's wallet on every chain with that same index, in one transaction. The database
  refuses a wallet whose index already means a different address or owner on another chain.

## Wallets

```
project ─> wallet_keys ──< master_wallets (one per chain) ──< wallets ──< transfers
            shared | isolated     custody | treasury | settlement   permanent (owner required)   same chain,
                                                                     temporary (expires_at)       enforced
                                                                     purpose: deposit | settlement | sweep
```

- A child's key is re-derived from `(key secret, derivation_index)`; the database only
  stores addresses and indexes.
- Index allocation is per key, inside the wallet-insert transaction: no duplicates, no gaps,
  stops at 2^31-1, refuses retired keys.
- Temporary wallets must have an `expires_at`; permanent ones never do. Settlement and sweep
  wallets are always temporary and may belong to no user (`owner_ref` null); deposit wallets
  always have an owner.
- A child's `chain_id` is always its master's. An address is unique per chain; EVM addresses are stored lower-case.
- A transfer must be recorded against a wallet on the same chain.
- Retiring a master frees its slot, so a replacement (key rotation) can be created.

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
