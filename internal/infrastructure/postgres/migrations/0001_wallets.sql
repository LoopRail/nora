-- Wallets: the deposit addresses nora hands out, and how each one was derived.
--
-- Nothing secret lives here. The mnemonic and the master key stay in Vault/Infisical;
-- an address's private key is re-derived on demand from (scheme, derivation_index).

-- Shared trigger: keep updated_at honest without every writer remembering to.
CREATE FUNCTION set_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.updated_at = now();
    RETURN NEW;
END $$;

-- How addresses are derived from the mnemonic. A wallet records the scheme it was made
-- with, so a different derivation path can be introduced later without orphaning the
-- addresses already issued. Rows are never deleted: wallets point at them.
CREATE TABLE derivation_schemes (
    id            text        PRIMARY KEY,
    network_type  text        NOT NULL CHECK (network_type IN ('evm', 'svm', 'stellar')),
    path_template text        NOT NULL CHECK (path_template LIKE '%{index}%'),
    description   text        NOT NULL DEFAULT '',
    is_current    boolean     NOT NULL DEFAULT false,
    created_at    timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, network_type)
);

-- At most one scheme per network is used for NEW wallets.
CREATE UNIQUE INDEX derivation_schemes_one_current ON derivation_schemes (network_type) WHERE is_current;

INSERT INTO derivation_schemes (id, network_type, path_template, description, is_current) VALUES
    ('v1-evm', 'evm', 'm/44''/60/0''/0/{index}',
     'nora v1: BIP-44 with an UNHARDENED coin type, so it differs from MetaMask and Ledger. Pinned by the wallet tests; addresses already issued depend on it.', true),
    ('v1-svm', 'svm', 'm/44''/501/0''/0''/{index}''',
     'nora v1: SLIP-10 ed25519 with an unhardened coin type 501, so it differs from Phantom. Account, change and index are hardened.', true);

-- The next free derivation index per scheme. Allocate with allocate_derivation_index();
-- do not read and increment by hand.
CREATE TABLE derivation_counters (
    scheme_id  text   PRIMARY KEY REFERENCES derivation_schemes (id),
    next_index bigint NOT NULL DEFAULT 0 CHECK (next_index BETWEEN 0 AND 2147483648)
);

INSERT INTO derivation_counters (scheme_id) SELECT id FROM derivation_schemes;

-- Atomically hands out the next index. It runs inside the caller's transaction, so if the
-- wallet insert that follows fails and rolls back, the index is handed back too (unlike a
-- sequence, which leaves gaps). Concurrent callers queue on the counter row. Indexes stop
-- at 2^31-1: from 2^31 up a derivation index is out of spec (see wallet.MaxIndex).
CREATE FUNCTION allocate_derivation_index(p_scheme text) RETURNS integer LANGUAGE plpgsql AS $$
DECLARE
    allocated bigint;
BEGIN
    UPDATE derivation_counters
       SET next_index = next_index + 1
     WHERE scheme_id = p_scheme AND next_index <= 2147483647
    RETURNING next_index - 1 INTO allocated;

    IF allocated IS NULL THEN
        RAISE EXCEPTION 'no derivation index available for scheme "%" (unknown scheme or exhausted)', p_scheme;
    END IF;
    RETURN allocated::integer;
END $$;

CREATE TABLE wallets (
    id               uuid        PRIMARY KEY DEFAULT gen_random_uuid(),

    -- The consuming system's id for whoever this wallet belongs to (the backend's user id).
    -- Opaque on purpose: nora and the backend are separate services with separate databases.
    owner_ref        text        NOT NULL CHECK (owner_ref <> ''),

    network_type     text        NOT NULL,
    scheme_id        text        NOT NULL,
    derivation_index integer     NOT NULL CHECK (derivation_index >= 0), -- integer tops out at 2^31-1, the BIP-44 limit
    address          text        NOT NULL CHECK (address <> ''),
    label            text,
    status           text        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled', 'retired')),
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    retired_at       timestamptz,

    -- The scheme must belong to the same network as the wallet.
    CONSTRAINT wallets_scheme_matches_network
        FOREIGN KEY (scheme_id, network_type) REFERENCES derivation_schemes (id, network_type),

    -- An index is used once per scheme, and an address once per network.
    CONSTRAINT wallets_derivation_unique UNIQUE (scheme_id, derivation_index),
    CONSTRAINT wallets_address_unique    UNIQUE (network_type, address),

    -- EVM addresses are stored lower-case, exactly as the watch list and the indexer use
    -- them. (Solana and Stellar addresses are case-sensitive and stored as given.)
    CONSTRAINT wallets_evm_address_format
        CHECK (network_type <> 'evm' OR address ~ '^0x[0-9a-f]{40}$'),

    CONSTRAINT wallets_retired_consistent CHECK ((status = 'retired') = (retired_at IS NOT NULL))
);

CREATE INDEX wallets_owner_idx ON wallets (owner_ref);

-- One live deposit address per owner per network. An EVM address already works on every
-- EVM chain, so there is no per-chain wallet. Retire a wallet to issue a replacement.
CREATE UNIQUE INDEX wallets_one_active_per_owner_network ON wallets (owner_ref, network_type) WHERE status = 'active';

CREATE TRIGGER wallets_set_updated_at BEFORE UPDATE ON wallets FOR EACH ROW EXECUTE FUNCTION set_updated_at();
