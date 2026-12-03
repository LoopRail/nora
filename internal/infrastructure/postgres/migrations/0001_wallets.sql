-- Wallets: master wallets (roots) and the child wallets derived from them.
--
-- Nothing secret lives here. A master wallet stores only a pointer to its secret in
-- Vault/Infisical; a child's private key is re-derived on demand from
-- (master, derivation_index) using the master's derivation scheme.

-- Shared trigger: keep updated_at honest without every writer remembering to.
CREATE FUNCTION set_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.updated_at = now();
    RETURN NEW;
END $$;

-- How addresses are derived from a master's secret. A master records its scheme, so a
-- different derivation path can be introduced later (for new masters) without orphaning
-- the addresses already issued. Rows are never deleted: masters point at them.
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

-- A wallet key: one secret (an HD seed held in the vault) plus the counter that hands out
-- derivation indexes from it. Nothing secret lives here; secret_ref says where it is.
--
-- scope decides how far a key reaches, and so whether addresses are the same across chains:
--   shared    one key serves several chains of one project and purpose (say Base and Celo).
--             Index N derives the same address on every one of those chains, so a person
--             keeps ONE address across all of them.
--   isolated  one key serves exactly one chain. Each chain's addresses are distinct.
CREATE TABLE wallet_keys (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    secret_ref   text        NOT NULL UNIQUE CHECK (secret_ref <> ''),   -- a vault path or key name, never the secret itself
    network_type text        NOT NULL,
    scheme_id    text        NOT NULL,
    project_ref  text        NOT NULL CHECK (project_ref <> ''),         -- the consuming system's project id; opaque, like owner_ref
    purpose      text        NOT NULL CHECK (purpose IN ('custody', 'treasury', 'settlement')),
    scope        text        NOT NULL CHECK (scope IN ('shared', 'isolated')),
    status       text        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'retired')),

    -- The next free derivation index. Allocate with allocate_derivation_index(); do not
    -- read and increment by hand.
    next_index   bigint      NOT NULL DEFAULT 0 CHECK (next_index BETWEEN 0 AND 2147483648),

    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT wallet_keys_scheme_matches_network
        FOREIGN KEY (scheme_id, network_type) REFERENCES derivation_schemes (id, network_type),
    UNIQUE (id, network_type, project_ref, purpose, scope)   -- lets masters prove they match their key
);

CREATE TRIGGER wallet_keys_set_updated_at BEFORE UPDATE ON wallet_keys FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Atomically hands out a key's next derivation index. It runs inside the caller's
-- transaction, so if the wallet insert that follows fails and rolls back, the index is
-- handed back too (unlike a sequence, which leaves gaps). Concurrent callers queue on the
-- key's row. Indexes stop at 2^31-1: from 2^31 up a derivation index is out of spec (see
-- wallet.MaxIndex). Retired keys hand out nothing.
--
-- For a shared key, allocate ONCE and create the person's wallet on every chain with that
-- same index, in one transaction.
CREATE FUNCTION allocate_derivation_index(p_key uuid) RETURNS integer LANGUAGE plpgsql AS $$
DECLARE
    allocated bigint;
BEGIN
    UPDATE wallet_keys
       SET next_index = next_index + 1
     WHERE id = p_key AND status = 'active' AND next_index <= 2147483647
    RETURNING next_index - 1 INTO allocated;

    IF allocated IS NULL THEN
        RAISE EXCEPTION 'no derivation index available for key "%" (unknown, retired or exhausted)', p_key;
    END IF;
    RETURN allocated::integer;
END $$;

-- A master wallet: a project's root on ONE chain, derived from a key. Each chain a project
-- uses has its own master (and a project can have one per purpose: custody, treasury,
-- settlement). Several masters on different chains may share a key when its scope is
-- 'shared'; an 'isolated' key has exactly one master.
CREATE TABLE master_wallets (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    name         text        NOT NULL UNIQUE CHECK (name <> ''),
    key_id       uuid        NOT NULL,
    chain_id     bigint      NOT NULL,   -- as configured for the chain in nora (see the chain registry)

    -- Copies of the key's own fields, enforced equal by the foreign key below: a master
    -- cannot use a key that belongs to another project, purpose or network.
    network_type text        NOT NULL,
    project_ref  text        NOT NULL,
    purpose      text        NOT NULL,
    key_scope    text        NOT NULL,

    status       text        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'retired')),
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT master_wallets_matches_key
        FOREIGN KEY (key_id, network_type, project_ref, purpose, key_scope)
        REFERENCES wallet_keys (id, network_type, project_ref, purpose, scope),
    UNIQUE (id, chain_id, network_type)   -- lets children prove they share their master's chain
);

-- One live master per project, chain and purpose.
CREATE UNIQUE INDEX master_wallets_one_active ON master_wallets (project_ref, chain_id, purpose) WHERE status = 'active';

-- An isolated key serves one master, ever: that is what keeps chains' addresses distinct.
CREATE UNIQUE INDEX master_wallets_isolated_key_unique ON master_wallets (key_id) WHERE key_scope = 'isolated';

CREATE INDEX master_wallets_key_idx ON master_wallets (key_id);

CREATE TRIGGER master_wallets_set_updated_at BEFORE UPDATE ON master_wallets FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Child wallets. A person can have as many as they like. Permanent ones are long-lived
-- deposit addresses; temporary ones exist for a purpose (a settlement, a sweep) and expire.
CREATE TABLE wallets (
    id               uuid        PRIMARY KEY DEFAULT gen_random_uuid(),

    master_id        uuid        NOT NULL,
    chain_id         bigint      NOT NULL,   -- always the master's chain
    network_type     text        NOT NULL,
    derivation_index integer     NOT NULL CHECK (derivation_index >= 0), -- integer tops out at 2^31-1, the BIP-44 limit
    address          text        NOT NULL CHECK (address <> ''),

    -- The consuming system's id for whoever this wallet belongs to (the backend's user id).
    -- Opaque on purpose: nora and the backend are separate services with separate databases.
    -- Null for wallets that belong to no user (a settlement or sweep wallet).
    owner_ref        text        CHECK (owner_ref <> ''),

    kind             text        NOT NULL DEFAULT 'permanent' CHECK (kind IN ('permanent', 'temporary')),
    purpose          text        NOT NULL DEFAULT 'deposit' CHECK (purpose IN ('deposit', 'settlement', 'sweep')),
    label            text,
    expires_at       timestamptz,
    status           text        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled', 'retired')),
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    retired_at       timestamptz,

    -- A child belongs to one master and shares its chain and network.
    CONSTRAINT wallets_master_matches_chain
        FOREIGN KEY (master_id, chain_id, network_type) REFERENCES master_wallets (id, chain_id, network_type),

    -- An index is used once per master, and an address once per chain.
    CONSTRAINT wallets_derivation_unique UNIQUE (master_id, derivation_index),
    CONSTRAINT wallets_address_unique    UNIQUE (chain_id, address),
    UNIQUE (id, chain_id),   -- lets transfers prove they share their wallet's chain

    -- EVM addresses are stored lower-case, exactly as the watch list and the indexer use
    -- them. (Solana and Stellar addresses are case-sensitive and stored as given.)
    CONSTRAINT wallets_evm_address_format
        CHECK (network_type <> 'evm' OR address ~ '^0x[0-9a-f]{40}$'),

    CONSTRAINT wallets_retired_consistent CHECK ((status = 'retired') = (retired_at IS NOT NULL)),

    -- Temporary wallets must say when they stop being used; permanent ones never expire.
    CONSTRAINT wallets_expiry_matches_kind CHECK ((kind = 'temporary') = (expires_at IS NOT NULL)),

    -- Only deposit wallets belong to a user and can be permanent; settlement and sweep wallets are temporary.
    CONSTRAINT wallets_purpose_matches_kind CHECK (purpose = 'deposit' OR kind = 'temporary'),
    CONSTRAINT wallets_deposit_has_owner    CHECK (purpose <> 'deposit' OR owner_ref IS NOT NULL)
);

CREATE INDEX wallets_owner_idx ON wallets (owner_ref) WHERE owner_ref IS NOT NULL;
CREATE INDEX wallets_master_idx ON wallets (master_id);
-- Finding temporary wallets that are due to expire.
CREATE INDEX wallets_expiring_idx ON wallets (expires_at) WHERE kind = 'temporary' AND status = 'active';

CREATE TRIGGER wallets_set_updated_at BEFORE UPDATE ON wallets FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Under a shared key, index N is ONE address and ONE person on every chain: the same
-- wallet seen from several chains. Refuse a wallet that contradicts its siblings.
-- (Allocation hands each index out once, so this guards against hand-written inserts.)
CREATE FUNCTION wallets_shared_key_consistent() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (
        SELECT 1
          FROM wallets w
          JOIN master_wallets wm ON wm.id = w.master_id
          JOIN master_wallets nm ON nm.id = NEW.master_id AND nm.key_id = wm.key_id
         WHERE w.derivation_index = NEW.derivation_index
           AND w.master_id <> NEW.master_id   -- same-master clashes are the unique constraint's job
           AND (w.address <> NEW.address OR w.owner_ref IS DISTINCT FROM NEW.owner_ref)
    ) THEN
        RAISE EXCEPTION 'index % of this key already belongs to a different address or owner on another chain', NEW.derivation_index;
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER wallets_shared_key_consistent BEFORE INSERT OR UPDATE OF master_id, derivation_index, address, owner_ref
    ON wallets FOR EACH ROW EXECUTE FUNCTION wallets_shared_key_consistent();
