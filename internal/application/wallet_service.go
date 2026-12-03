package application

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/logger"
	"github.com/LoopRail/nora/pkg/vault"
)

// WalletService creates master wallets and the wallets derived from them, and keeps the
// indexer's address registry in step.
//
// The database is the source of truth for which addresses are ours. The registry is
// derived state the indexer reads. When a registry write fails after the database has
// committed, the operation still succeeds and the failure is logged as an error:
// SyncWatchList (run at start-up and from time to time) puts the registry right.
type WalletService struct {
	wallets  ports.WalletRepository
	seeds    ports.SeedProvider
	registry ports.AddressRegistry
	chains   map[string]domain.Chain
}

// NewWalletService wires the service. chains is the configured chain registry: a master
// can only be activated on chains that are in it.
func NewWalletService(wallets ports.WalletRepository, seeds ports.SeedProvider, registry ports.AddressRegistry, chains map[string]domain.Chain) *WalletService {
	return &WalletService{wallets: wallets, seeds: seeds, registry: registry, chains: chains}
}

// CreateMasterInput describes a master wallet to create.
type CreateMasterInput struct {
	Name       string
	ProjectRef string
	Network    domain.NetworkType
	Purpose    domain.MasterPurpose
	// SecretRef is the vault path of the secret holding the master's mnemonic.
	SecretRef string
	// Chains are the chains to activate it on, by configured name or chain id.
	Chains []string
}

// CreateMaster registers a master wallet and activates it on its chains. Everything is
// checked before anything is written: the chains must be configured and belong to the
// master's network, and the secret must load and derive an address. If activating a chain
// fails after the master exists, the master is retired so a half-set-up one is not left behind.
func (s *WalletService) CreateMaster(ctx context.Context, in CreateMasterInput) (domain.MasterWallet, error) {
	spec := domain.NewMasterWallet{Name: in.Name, ProjectRef: in.ProjectRef, Network: in.Network, Purpose: in.Purpose, SecretRef: in.SecretRef}
	if err := spec.Validate(); err != nil {
		return domain.MasterWallet{}, err
	}
	chains := make([]domain.Chain, 0, len(in.Chains))
	for _, ref := range in.Chains {
		c, err := s.resolveChain(ref, in.Network)
		if err != nil {
			return domain.MasterWallet{}, err
		}
		chains = append(chains, c)
	}
	if err := s.checkSecret(ctx, in.SecretRef, in.Network); err != nil {
		return domain.MasterWallet{}, err
	}

	m, err := s.wallets.CreateMaster(ctx, spec)
	if err != nil {
		return domain.MasterWallet{}, err
	}
	for _, c := range chains {
		if err := s.wallets.EnableChain(ctx, m.ID, c.ChainID); err != nil {
			if rerr := s.wallets.RetireMaster(ctx, m.ID); rerr != nil {
				logger.Error("could not retire a half-created master wallet", "master", m.ID, "error", rerr)
			}
			return domain.MasterWallet{}, fmt.Errorf("activating %s: %w", c.Name, err)
		}
	}
	return s.wallets.GetMaster(ctx, m.ID)
}

// checkSecret proves the secret loads and derives an address, so a typo in the path is
// caught when the master is created and not when the first customer needs a wallet.
func (s *WalletService) checkSecret(ctx context.Context, ref string, network domain.NetworkType) error {
	derive, err := s.seeds.Deriver(ctx, ref, network)
	if err == nil {
		_, err = derive(0)
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, vault.ErrNotFound), errors.Is(err, vault.ErrKeyNotFound):
		return fmt.Errorf("%w: the master secret %q was not found", domain.ErrInvalid, ref)
	}
	return fmt.Errorf("checking the master secret %q: %w", ref, err)
}

// EnableChain activates a master on a chain and starts watching its wallets there.
func (s *WalletService) EnableChain(ctx context.Context, masterID, chainRef string) error {
	m, err := s.wallets.GetMaster(ctx, masterID)
	if err != nil {
		return err
	}
	c, err := s.resolveChain(chainRef, m.Network)
	if err != nil {
		return err
	}
	if err := s.wallets.EnableChain(ctx, masterID, c.ChainID); err != nil {
		return err
	}
	addrs, err := s.wallets.MasterAddresses(ctx, masterID)
	if err != nil {
		s.registryOutOfDate("listing the master's wallets", err, "master", masterID, "chain", c.ChainID)
		return nil
	}
	s.register(ctx, c.ChainID, addrs)
	return nil
}

// DisableChain stops watching a master's wallets on a chain. Their history is kept.
func (s *WalletService) DisableChain(ctx context.Context, masterID, chainRef string) error {
	m, err := s.wallets.GetMaster(ctx, masterID)
	if err != nil {
		return err
	}
	c, err := s.resolveChain(chainRef, m.Network)
	if err != nil {
		return err
	}
	if err := s.wallets.DisableChain(ctx, masterID, c.ChainID); err != nil {
		return err
	}
	addrs, err := s.wallets.MasterAddresses(ctx, masterID)
	if err != nil {
		s.registryOutOfDate("listing the master's wallets", err, "master", masterID, "chain", c.ChainID)
		return nil
	}
	s.unregister(ctx, c.ChainID, addrs)
	return nil
}

// CreateWallet derives a new wallet from a master and starts watching it on every chain
// the master is active on. The derivation index is allocated by the database in the same
// transaction as the insert, so concurrent callers never get the same one.
func (s *WalletService) CreateWallet(ctx context.Context, in domain.NewWallet) (domain.Wallet, error) {
	if err := in.Validate(timeNow()); err != nil {
		return domain.Wallet{}, err
	}
	m, err := s.wallets.GetMaster(ctx, in.MasterID)
	if err != nil {
		return domain.Wallet{}, err
	}
	if m.Status != domain.MasterActive {
		return domain.Wallet{}, fmt.Errorf("%w: %s", domain.ErrMasterRetired, m.ID)
	}
	derive, err := s.seeds.Deriver(ctx, m.SecretRef, m.Network)
	if err != nil {
		return domain.Wallet{}, fmt.Errorf("loading the master secret for %q: %w", m.Name, err)
	}
	w, err := s.wallets.CreateWallet(ctx, in, derive)
	if err != nil {
		return domain.Wallet{}, err
	}
	for _, chainID := range m.Chains {
		s.register(ctx, chainID, []string{w.Address})
	}
	return w, nil
}

// RetireWallet stops a wallet being used and watched.
func (s *WalletService) RetireWallet(ctx context.Context, walletID string) error {
	w, err := s.wallets.GetWallet(ctx, walletID)
	if err != nil {
		return err
	}
	m, err := s.wallets.GetMaster(ctx, w.MasterID)
	if err != nil {
		return err
	}
	if err := s.wallets.RetireWallet(ctx, walletID); err != nil {
		return err
	}
	for _, chainID := range m.Chains {
		s.unregister(ctx, chainID, []string{w.Address})
	}
	return nil
}

// SyncWatchList makes sure every address that should be watched is in the registry, on
// every configured chain, and returns how many it added. Run it when the indexer starts
// and now and then: it heals any registry write that failed. It only adds. Addresses
// someone registered by hand (`nora watch`) are left alone.
func (s *WalletService) SyncWatchList(ctx context.Context) (int, error) {
	names := make([]string, 0, len(s.chains))
	for n := range s.chains {
		names = append(names, n)
	}
	sort.Strings(names)

	added := 0
	var errs []error
	for _, name := range names {
		chain := s.chains[name]
		want, err := s.wallets.WatchAddresses(ctx, chain.ChainID)
		if err != nil {
			errs = append(errs, fmt.Errorf("chain %s: %w", name, err))
			continue
		}
		for _, addr := range want {
			has, err := s.registry.HasAddress(ctx, chain.ChainID, addr)
			if err != nil {
				errs = append(errs, fmt.Errorf("chain %s: %w", name, err))
				break
			}
			if has {
				continue
			}
			if err := s.registry.AddAddress(ctx, chain.ChainID, addr); err != nil {
				errs = append(errs, fmt.Errorf("chain %s: %w", name, err))
				break
			}
			added++
		}
	}
	return added, errors.Join(errs...)
}

// resolveChain finds a configured chain by name or chain id and checks it belongs to the
// network. The repository cannot do this: only the configuration knows the chains.
func (s *WalletService) resolveChain(ref string, network domain.NetworkType) (domain.Chain, error) {
	ref = strings.TrimSpace(ref)
	var found *domain.Chain
	if c, ok := s.chains[ref]; ok {
		found = &c
	} else if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		if c, _, ok := domain.ChainByID(s.chains, id); ok {
			found = &c
		}
	}
	if found == nil {
		return domain.Chain{}, fmt.Errorf("%w: unknown chain %q (configured: %s)", domain.ErrInvalid, ref, strings.Join(s.chainNames(), ", "))
	}
	if found.NetworkType != network {
		return domain.Chain{}, fmt.Errorf("%w: chain %q is a %s chain, but the master wallet is for %s", domain.ErrInvalid, ref, found.NetworkType, network)
	}
	return *found, nil
}

func (s *WalletService) chainNames() []string {
	names := make([]string, 0, len(s.chains))
	for n := range s.chains {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func (s *WalletService) register(ctx context.Context, chainID int64, addrs []string) {
	for _, a := range addrs {
		if err := s.registry.AddAddress(ctx, chainID, a); err != nil {
			s.registryOutOfDate("adding an address to the watch list", err, "chain", chainID, "address", a)
		}
	}
}

func (s *WalletService) unregister(ctx context.Context, chainID int64, addrs []string) {
	for _, a := range addrs {
		if err := s.registry.RemoveAddress(ctx, chainID, a); err != nil {
			s.registryOutOfDate("removing an address from the watch list", err, "chain", chainID, "address", a)
		}
	}
}

func (s *WalletService) registryOutOfDate(what string, err error, kv ...any) {
	logger.Error("watch list is out of date: "+what+" failed; the database is correct and SyncWatchList will repair the registry",
		append([]any{"error", err}, kv...)...)
}
