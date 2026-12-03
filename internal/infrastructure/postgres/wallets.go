package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
)

// WalletStore is the Postgres implementation of ports.WalletRepository.
type WalletStore struct{ pool *pgxpool.Pool }

var _ ports.WalletRepository = (*WalletStore)(nil)

func NewWalletStore(pool *pgxpool.Pool) *WalletStore { return &WalletStore{pool: pool} }

const masterCols = `id, name, project_ref, network_type, scheme_id, purpose, secret_ref, status, created_at`

func scanMaster(row pgx.Row) (domain.MasterWallet, error) {
	var m domain.MasterWallet
	var network, purpose, status string
	err := row.Scan(&m.ID, &m.Name, &m.ProjectRef, &network, &m.SchemeID, &purpose, &m.SecretRef, &status, &m.CreatedAt)
	m.Network, m.Purpose, m.Status = domain.NetworkType(network), domain.MasterPurpose(purpose), domain.MasterStatus(status)
	return m, err
}

func (s *WalletStore) CreateMaster(ctx context.Context, n domain.NewMasterWallet) (domain.MasterWallet, error) {
	if err := n.Validate(); err != nil {
		return domain.MasterWallet{}, err
	}
	scheme := n.SchemeID
	if scheme == "" {
		err := s.pool.QueryRow(ctx, `SELECT id FROM derivation_schemes WHERE network_type = $1 AND is_current`, string(n.Network)).Scan(&scheme)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.MasterWallet{}, fmt.Errorf("%w: no derivation scheme is defined for network %s", domain.ErrInvalid, n.Network)
		}
		if err != nil {
			return domain.MasterWallet{}, err
		}
	}

	m, err := scanMaster(s.pool.QueryRow(ctx, `INSERT INTO master_wallets (name, project_ref, network_type, scheme_id, purpose, secret_ref)
	    VALUES ($1,$2,$3,$4,$5,$6) RETURNING `+masterCols,
		n.Name, n.ProjectRef, string(n.Network), scheme, string(n.Purpose), n.SecretRef))
	if pe := pgError(err); pe != nil {
		switch {
		case pe.Code == codeUniqueViolation && pe.ConstraintName == "master_wallets_one_active":
			return domain.MasterWallet{}, fmt.Errorf("%w: project %q already has a live %s master wallet for %s", domain.ErrAlreadyExists, n.ProjectRef, n.Purpose, n.Network)
		case pe.Code == codeUniqueViolation && pe.ConstraintName == "master_wallets_name_key":
			return domain.MasterWallet{}, fmt.Errorf("%w: a master wallet named %q", domain.ErrAlreadyExists, n.Name)
		case pe.Code == codeUniqueViolation && pe.ConstraintName == "master_wallets_secret_ref_key":
			return domain.MasterWallet{}, fmt.Errorf("%w: another master wallet already uses that secret", domain.ErrAlreadyExists)
		case pe.Code == codeForeignKey:
			return domain.MasterWallet{}, fmt.Errorf("%w: derivation scheme %q does not exist for network %s", domain.ErrInvalid, scheme, n.Network)
		}
	}
	return m, err
}

func (s *WalletStore) GetMaster(ctx context.Context, id string) (domain.MasterWallet, error) {
	if !isUUID(id) {
		return domain.MasterWallet{}, fmt.Errorf("%w: master wallet %q", domain.ErrNotFound, id)
	}
	m, err := scanMaster(s.pool.QueryRow(ctx, `SELECT `+masterCols+` FROM master_wallets WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.MasterWallet{}, fmt.Errorf("%w: master wallet %s", domain.ErrNotFound, id)
	}
	if err != nil {
		return domain.MasterWallet{}, err
	}
	rows, err := s.pool.Query(ctx, `SELECT chain_id FROM master_chains WHERE master_id = $1 AND status = 'active' ORDER BY chain_id`, id)
	if err != nil {
		return domain.MasterWallet{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var c int64
		if err := rows.Scan(&c); err != nil {
			return domain.MasterWallet{}, err
		}
		m.Chains = append(m.Chains, c)
	}
	return m, rows.Err()
}

func (s *WalletStore) RetireMaster(ctx context.Context, id string) error {
	if !isUUID(id) {
		return fmt.Errorf("%w: master wallet %q", domain.ErrNotFound, id)
	}
	tag, err := s.pool.Exec(ctx, `UPDATE master_wallets SET status = 'retired' WHERE id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: master wallet %s", domain.ErrNotFound, id)
	}
	return err
}

func (s *WalletStore) EnableChain(ctx context.Context, masterID string, chainID int64) error {
	if chainID <= 0 {
		return fmt.Errorf("%w: chain id %d", domain.ErrInvalid, chainID)
	}
	if !isUUID(masterID) {
		return fmt.Errorf("%w: master wallet %q", domain.ErrNotFound, masterID)
	}
	tag, err := s.pool.Exec(ctx, `INSERT INTO master_chains (master_id, chain_id, network_type)
	    SELECT id, $2, network_type FROM master_wallets WHERE id = $1 AND status = 'active'
	    ON CONFLICT (master_id, chain_id) DO UPDATE SET status = 'active'`, masterID, chainID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var status string
		switch err := s.pool.QueryRow(ctx, `SELECT status FROM master_wallets WHERE id = $1`, masterID).Scan(&status); {
		case errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("%w: master wallet %s", domain.ErrNotFound, masterID)
		case err != nil:
			return err
		}
		return fmt.Errorf("%w: %s", domain.ErrMasterRetired, masterID)
	}
	return nil
}

func (s *WalletStore) DisableChain(ctx context.Context, masterID string, chainID int64) error {
	if !isUUID(masterID) {
		return fmt.Errorf("%w: master wallet %q", domain.ErrNotFound, masterID)
	}
	tag, err := s.pool.Exec(ctx, `UPDATE master_chains SET status = 'disabled' WHERE master_id = $1 AND chain_id = $2`, masterID, chainID)
	if err == nil && tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: chain %d is not enabled for master wallet %s", domain.ErrNotFound, chainID, masterID)
	}
	return err
}

const walletCols = `id, master_id, network_type, derivation_index, address, owner_ref, kind, purpose, label, expires_at, status, created_at, retired_at`

func scanWallet(row pgx.Row) (domain.Wallet, error) {
	var w domain.Wallet
	var network, kind, purpose, status string
	var index int32
	var owner, label *string
	err := row.Scan(&w.ID, &w.MasterID, &network, &index, &w.Address, &owner, &kind, &purpose, &label, &w.ExpiresAt, &status, &w.CreatedAt, &w.RetiredAt)
	w.Network, w.Kind, w.Purpose, w.Status = domain.NetworkType(network), domain.WalletKind(kind), domain.WalletPurpose(purpose), domain.WalletStatus(status)
	w.DerivationIndex = uint32(index)
	w.OwnerRef, w.Label = derefString(owner), derefString(label)
	return w, err
}

func (s *WalletStore) CreateWallet(ctx context.Context, n domain.NewWallet, derive ports.AddressDeriver) (domain.Wallet, error) {
	n = n.WithDefaults()
	if err := n.Validate(time.Now()); err != nil {
		return domain.Wallet{}, err
	}
	if derive == nil {
		return domain.Wallet{}, fmt.Errorf("%w: no address deriver", domain.ErrInvalid)
	}
	if !isUUID(n.MasterID) {
		return domain.Wallet{}, fmt.Errorf("%w: master wallet %q", domain.ErrNotFound, n.MasterID)
	}

	// One transaction: if the derive or the insert fails, the index goes back.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.Wallet{}, err
	}
	defer tx.Rollback(ctx)

	var network, masterStatus string
	switch err := tx.QueryRow(ctx, `SELECT network_type, status FROM master_wallets WHERE id = $1`, n.MasterID).Scan(&network, &masterStatus); {
	case errors.Is(err, pgx.ErrNoRows):
		return domain.Wallet{}, fmt.Errorf("%w: master wallet %s", domain.ErrNotFound, n.MasterID)
	case err != nil:
		return domain.Wallet{}, err
	}
	if masterStatus != string(domain.MasterActive) {
		return domain.Wallet{}, fmt.Errorf("%w: %s", domain.ErrMasterRetired, n.MasterID)
	}
	net := domain.NetworkType(network)

	var index int32
	if err := tx.QueryRow(ctx, `SELECT allocate_derivation_index($1)`, n.MasterID).Scan(&index); err != nil {
		if pe := pgError(err); pe != nil && pe.Code == codeRaiseException && strings.Contains(pe.Message, "no derivation index available") {
			return domain.Wallet{}, fmt.Errorf("%w: master wallet %s", domain.ErrNoIndexAvailable, n.MasterID)
		}
		return domain.Wallet{}, err
	}

	raw, err := derive(uint32(index))
	if err != nil {
		return domain.Wallet{}, fmt.Errorf("deriving the address for index %d: %w", index, err)
	}
	address := domain.CanonicalAddress(net, raw)
	if err := domain.ValidateAddress(net, address); err != nil {
		return domain.Wallet{}, fmt.Errorf("the derived address for index %d is not usable: %w", index, err)
	}

	w, err := scanWallet(tx.QueryRow(ctx, `INSERT INTO wallets (master_id, network_type, derivation_index, address, owner_ref, kind, purpose, label, expires_at)
	    VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING `+walletCols,
		n.MasterID, network, index, address, nullIfEmpty(n.OwnerRef), string(n.Kind), string(n.Purpose), nullIfEmpty(n.Label), n.ExpiresAt))
	if err != nil {
		if pe := pgError(err); pe != nil && pe.Code == codeUniqueViolation {
			return domain.Wallet{}, fmt.Errorf("%w: wallet at index %d or address %s", domain.ErrAlreadyExists, index, address)
		}
		return domain.Wallet{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Wallet{}, err
	}
	return w, nil
}

func (s *WalletStore) GetWallet(ctx context.Context, id string) (domain.Wallet, error) {
	if !isUUID(id) {
		return domain.Wallet{}, fmt.Errorf("%w: wallet %q", domain.ErrNotFound, id)
	}
	w, err := scanWallet(s.pool.QueryRow(ctx, `SELECT `+walletCols+` FROM wallets WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Wallet{}, fmt.Errorf("%w: wallet %s", domain.ErrNotFound, id)
	}
	return w, err
}

func (s *WalletStore) FindWalletByAddress(ctx context.Context, network domain.NetworkType, address string) (domain.Wallet, error) {
	address = domain.CanonicalAddress(network, address)
	w, err := scanWallet(s.pool.QueryRow(ctx, `SELECT `+walletCols+` FROM wallets WHERE network_type = $1 AND address = $2`, string(network), address))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Wallet{}, fmt.Errorf("%w: wallet with address %s", domain.ErrNotFound, address)
	}
	return w, err
}

func (s *WalletStore) ListWallets(ctx context.Context, ownerRef string) ([]domain.Wallet, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+walletCols+` FROM wallets WHERE owner_ref = $1 ORDER BY created_at, id`, ownerRef)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Wallet
	for rows.Next() {
		w, err := scanWallet(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *WalletStore) RetireWallet(ctx context.Context, id string) error {
	if !isUUID(id) {
		return fmt.Errorf("%w: wallet %q", domain.ErrNotFound, id)
	}
	tag, err := s.pool.Exec(ctx, `UPDATE wallets SET status = 'retired', retired_at = COALESCE(retired_at, now()) WHERE id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: wallet %s", domain.ErrNotFound, id)
	}
	return err
}

func (s *WalletStore) MasterAddresses(ctx context.Context, masterID string) ([]string, error) {
	if !isUUID(masterID) {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT address FROM wallets WHERE master_id = $1 AND status = 'active' ORDER BY derivation_index`, masterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *WalletStore) WatchAddresses(ctx context.Context, chainID int64) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT w.address FROM wallets w
	    JOIN master_chains mc ON mc.master_id = w.master_id AND mc.chain_id = $1 AND mc.status = 'active'
	    WHERE w.status = 'active' ORDER BY w.address`, chainID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
