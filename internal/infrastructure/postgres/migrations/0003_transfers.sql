-- Transfers: every token movement the indexer sees to or from a wallet, kept permanently.
--
-- This table is also the durable hand-off to the ledger. The indexer inserts a row when it
-- sees a deposit, marks it confirmed when it is final, and a worker credits confirmed
-- deposits in Blnk and records the result. Nothing is "in flight" in memory, so a crash
-- cannot lose a deposit, and a restart cannot credit one twice.

CREATE TABLE transfers (
    id               uuid        PRIMARY KEY DEFAULT gen_random_uuid(),

    -- What the chain says. (chain_id, tx_hash, log_index) identifies a transfer: the same
    -- transaction mined into a different block after a re-org is still the same transfer.
    chain_id         bigint      NOT NULL,
    tx_hash          text        NOT NULL CHECK (tx_hash <> ''),
    log_index        integer     NOT NULL CHECK (log_index >= 0),

    master_id        uuid        NOT NULL,   -- the wallet's master, so the chain can be checked against it
    wallet_id        uuid        NOT NULL,
    direction        text        NOT NULL CHECK (direction IN ('incoming', 'outgoing')),
    token            text        NOT NULL CHECK (token <> ''),   -- contract / mint / issuer as configured
    symbol           text        NOT NULL CHECK (symbol <> ''),
    from_address     text        NOT NULL,
    to_address       text        NOT NULL,

    -- Base units (USDC: 6 decimals, Stellar: 7). numeric(78,0) holds any uint256 exactly.
    amount           numeric(78, 0) NOT NULL CHECK (amount > 0),

    block_number     bigint      NOT NULL CHECK (block_number >= 0),
    block_hash       text        NOT NULL DEFAULT '',
    memo             text        NOT NULL DEFAULT '',   -- Stellar memo or muxed id

    status           text        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'confirmed', 'dropped')),

    -- The idempotency key sent to Blnk. Generated from the natural key so it can never
    -- disagree with it: re-sending the same transfer always carries the same reference.
    ledger_reference text GENERATED ALWAYS AS ('deposit:' || chain_id || ':' || tx_hash || ':' || log_index) STORED,
    ledger_transaction_id text,
    credited_at      timestamptz,

    detected_at      timestamptz NOT NULL DEFAULT now(),
    confirmed_at     timestamptz,
    dropped_at       timestamptz,
    updated_at       timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT transfers_natural_key UNIQUE (chain_id, tx_hash, log_index),

    -- A transfer is recorded against a wallet, and must be on a chain its master is active
    -- on. An EVM address is the same on every chain, so a deposit on ANY of the master's
    -- chains credits the wallet; a transfer on a chain the master does not use is refused.
    CONSTRAINT transfers_wallet_of_master FOREIGN KEY (wallet_id, master_id) REFERENCES wallets (id, master_id),
    CONSTRAINT transfers_chain_of_master  FOREIGN KEY (master_id, chain_id)  REFERENCES master_chains (master_id, chain_id),

    CONSTRAINT transfers_confirmed_consistent CHECK ((status = 'confirmed') = (confirmed_at IS NOT NULL)),
    CONSTRAINT transfers_dropped_consistent   CHECK ((status = 'dropped')   = (dropped_at   IS NOT NULL)),

    -- Only a confirmed, incoming transfer can be credited, and credited means a ledger id exists.
    CONSTRAINT transfers_credit_needs_confirmation CHECK (credited_at IS NULL OR (status = 'confirmed' AND direction = 'incoming')),
    CONSTRAINT transfers_credit_has_ledger_id      CHECK ((credited_at IS NULL) = (ledger_transaction_id IS NULL))
);

CREATE INDEX transfers_wallet_idx ON transfers (wallet_id, detected_at DESC);

-- The crediting queue: confirmed incoming transfers not yet recorded in the ledger,
-- oldest first. Workers claim rows with FOR UPDATE SKIP LOCKED, so several can run at once.
CREATE INDEX transfers_to_credit_idx ON transfers (confirmed_at)
    WHERE status = 'confirmed' AND direction = 'incoming' AND credited_at IS NULL;

-- The money rules, enforced by the database so no code path can break them.
CREATE FUNCTION transfers_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    -- What the chain said never changes once recorded.
    IF NEW.chain_id <> OLD.chain_id OR NEW.tx_hash <> OLD.tx_hash OR NEW.log_index <> OLD.log_index
       OR NEW.wallet_id <> OLD.wallet_id OR NEW.master_id <> OLD.master_id OR NEW.direction <> OLD.direction
       OR NEW.token <> OLD.token OR NEW.symbol <> OLD.symbol
       OR NEW.from_address <> OLD.from_address OR NEW.to_address <> OLD.to_address
       OR NEW.amount <> OLD.amount THEN
        RAISE EXCEPTION 'a recorded transfer''s parties, token and amount cannot be changed (transfer %)', OLD.id;
    END IF;

    -- A confirmed transfer is final: no status change, no moving it to another block.
    IF OLD.status = 'confirmed' AND (NEW.status <> 'confirmed'
       OR NEW.block_number <> OLD.block_number OR NEW.block_hash <> OLD.block_hash) THEN
        RAISE EXCEPTION 'a confirmed transfer is final (transfer %)', OLD.id;
    END IF;

    -- pending -> confirmed | dropped, and dropped -> pending (re-mined after a re-org).
    -- A dropped transfer cannot jump straight to confirmed: it must be seen again first.
    IF OLD.status = 'dropped' AND NEW.status = 'confirmed' THEN
        RAISE EXCEPTION 'a dropped transfer must be seen again (pending) before it can confirm (transfer %)', OLD.id;
    END IF;

    -- Once credited, the ledger record is permanent.
    IF OLD.credited_at IS NOT NULL AND (NEW.credited_at IS DISTINCT FROM OLD.credited_at
       OR NEW.ledger_transaction_id IS DISTINCT FROM OLD.ledger_transaction_id) THEN
        RAISE EXCEPTION 'a credited transfer''s ledger record cannot be changed (transfer %)', OLD.id;
    END IF;

    -- Coming back from dropped clears the drop marker so the consistency checks hold.
    IF OLD.status = 'dropped' AND NEW.status = 'pending' THEN
        NEW.dropped_at = NULL;
    END IF;

    NEW.updated_at = now();
    RETURN NEW;
END $$;

CREATE TRIGGER transfers_guard BEFORE UPDATE ON transfers FOR EACH ROW EXECUTE FUNCTION transfers_guard();
