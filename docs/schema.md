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
