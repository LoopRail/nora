-- Which Blnk ledger balance receives deposits to a wallet, per currency.
--
-- The balance is created by whoever owns the ledger relationship (today the backend);
-- nora only needs to know where to credit. Several wallets may share one balance (a
-- user's single USDC balance across networks), so ledger_balance_id is deliberately not unique.

CREATE TABLE wallet_ledger_balances (
    wallet_id         uuid        NOT NULL REFERENCES wallets (id),
    currency          text        NOT NULL CHECK (currency <> ''),   -- the token symbol, e.g. USDC
    ledger_balance_id text        NOT NULL CHECK (ledger_balance_id <> ''),
    created_at        timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (wallet_id, currency)
);

CREATE INDEX wallet_ledger_balances_balance_idx ON wallet_ledger_balances (ledger_balance_id);
