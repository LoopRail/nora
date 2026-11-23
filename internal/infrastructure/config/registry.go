package config

import (
	"errors"
	"fmt"
	"sort"

	"github.com/ethereum/go-ethereum/common"

	"github.com/LoopRail/nora/internal/consts"
	"github.com/LoopRail/nora/internal/domain"
)

// ValidateChains checks the chain registry as a whole and reports every
// problem found, so a bad config is fixed in one pass rather than one error at
// a time. Rules:
//
//   - chain ids are positive and unique across all chains
//   - EVM chains use their real EIP-155 id, which must stay outside the range
//     reserved for synthetic ids; every other network must sit inside it
//   - the network type is one the indexer can run
//   - the RPC endpoints are well formed and confirmations are positive
//   - every chain tracks at least one token whose address is valid for that
//     network and whose symbol is unique on the chain
func ValidateChains(chains map[string]ChainConfig) error {
	names := make([]string, 0, len(chains))
	for name := range chains {
		names = append(names, name)
	}
	sort.Strings(names)

	var errs []error
	seen := make(map[int64]string, len(chains))
	for _, name := range names {
		ch := chains[name]
		fail := func(format string, a ...any) {
			errs = append(errs, fmt.Errorf("chain %q: "+format, append([]any{name}, a...)...))
		}

		if ch.ChainID <= 0 {
			fail("chain_id must be positive, got %d", ch.ChainID)
		} else if other, dup := seen[ch.ChainID]; dup {
			fail("chain_id %d is already used by %q", ch.ChainID, other)
		} else {
			seen[ch.ChainID] = name
		}

		switch ch.NetworkType {
		case domain.EVM:
			if ch.ChainID >= consts.NonEVMChainIDMin && ch.ChainID <= consts.NonEVMChainIDMax {
				fail("EVM chain_id %d is inside the range reserved for non-EVM chains (%d-%d)",
					ch.ChainID, consts.NonEVMChainIDMin, consts.NonEVMChainIDMax)
			}
		case domain.SVM, domain.Stellar:
			if ch.ChainID < consts.NonEVMChainIDMin || ch.ChainID > consts.NonEVMChainIDMax {
				fail("%s chain_id %d must be inside the reserved range %d-%d",
					ch.NetworkType, ch.ChainID, consts.NonEVMChainIDMin, consts.NonEVMChainIDMax)
			}
		default:
			fail("unsupported network_type %q", ch.NetworkType)
		}

		if err := ch.RPC.Validate(); err != nil {
			fail("%v", err)
		}
		if ch.Confirmations < 1 {
			fail("confirmations must be at least 1, got %d", ch.Confirmations)
		}

		if len(ch.Tokens) == 0 {
			fail("at least one token is required")
		}
		symbols := map[string]struct{}{}
		for _, tok := range ch.Tokens {
			for _, e := range validateToken(ch.NetworkType, tok) {
				fail("token %q: %v", tok.Symbol, e)
			}
			if _, dup := symbols[tok.Symbol]; dup {
				fail("token symbol %q is listed twice", tok.Symbol)
			}
			symbols[tok.Symbol] = struct{}{}
		}
	}
	return errors.Join(errs...)
}

func validateToken(network domain.NetworkType, tok domain.Token) []error {
	var errs []error
	if tok.Symbol == "" {
		errs = append(errs, errors.New("symbol is required"))
	}
	if tok.Decimals < 1 {
		errs = append(errs, fmt.Errorf("decimals must be positive, got %d", tok.Decimals))
	}
	if tok.EventDecimals < 0 {
		errs = append(errs, fmt.Errorf("event_decimals must not be negative, got %d", tok.EventDecimals))
	}

	switch network {
	case domain.EVM:
		if !common.IsHexAddress(tok.Address) {
			errs = append(errs, fmt.Errorf("address %q is not a valid EVM address", tok.Address))
		}
		if tok.EventAddress != "" && !common.IsHexAddress(tok.EventAddress) {
			errs = append(errs, fmt.Errorf("event_address %q is not a valid EVM address", tok.EventAddress))
		}
	case domain.SVM:
		if !domain.IsSolanaAddress(tok.Address) {
			errs = append(errs, fmt.Errorf("address %q is not a valid Solana mint", tok.Address))
		}
	case domain.Stellar:
		if !domain.IsStellarAccount(tok.Address) {
			errs = append(errs, fmt.Errorf("address %q is not a valid Stellar issuer account", tok.Address))
		}
	}
	if network != domain.EVM && (tok.EventAddress != "" || tok.EventDecimals != 0) {
		errs = append(errs, errors.New("event_address/event_decimals are only supported on EVM chains"))
	}
	return errs
}

// ChainIDMigration renames the persisted state of a chain whose id changed.
type ChainIDMigration struct {
	From, To int64
	Network  domain.NetworkType
}

// ChainIDMigrations lists every chain id that has been renamed.
var ChainIDMigrations = []ChainIDMigration{
	// Solana mainnet used 1, which is Ethereum mainnet's id.
	{From: consts.LegacyChainIDSolanaMainnet, To: consts.ChainIDSolanaMainnet, Network: domain.SVM},
}

// ApplicableMigrations returns the migrations relevant to this config: the new
// id is configured with the expected network type and the old id is not in use.
// A deployment that legitimately runs Ethereum mainnet (id 1) is therefore
// never touched.
func (t TokensConfig) ApplicableMigrations() []ChainIDMigration {
	var out []ChainIDMigration
	for _, m := range ChainIDMigrations {
		var hasNew, hasOld bool
		for _, ch := range t.Chains {
			if ch.ChainID == m.To && ch.NetworkType == m.Network {
				hasNew = true
			}
			if ch.ChainID == m.From {
				hasOld = true
			}
		}
		if hasNew && !hasOld {
			out = append(out, m)
		}
	}
	return out
}
