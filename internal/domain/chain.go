package domain

import (
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/ethereum/go-ethereum/common"

	"github.com/LoopRail/nora/internal/consts"
)

// Permit types a token may support.
const (
	PermitEIP2612 PermitType = PermitType(consts.PermitEIP2612)
	PermitNone    PermitType = PermitType(consts.PermitNone)
)

// RPC holds a chain's node endpoints. For Stellar, HTTP is a Horizon server.
type RPC struct {
	HTTP string
	WSS  string
}

// Validate reports malformed endpoints without echoing them: RPC URLs routinely
// carry API keys.
func (r RPC) Validate() error {
	if r.HTTP == "" {
		return fmt.Errorf("rpc.http is required")
	}
	if !strings.HasPrefix(r.HTTP, "http://") && !strings.HasPrefix(r.HTTP, "https://") {
		return fmt.Errorf("rpc.http must be a full URL (http:// or https://), got %s", RedactURL(r.HTTP))
	}
	if r.WSS != "" && !strings.HasPrefix(r.WSS, "ws://") && !strings.HasPrefix(r.WSS, "wss://") {
		return fmt.Errorf("rpc.wss must be a full URL (ws:// or wss://), got %s", RedactURL(r.WSS))
	}
	return nil
}

// RedactURL reduces an endpoint to scheme://host so it can be logged or put in
// an error. RPC URLs routinely carry API keys in the path or query string.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "<redacted>"
	}
	return u.Scheme + "://" + u.Host
}

// Chain is one network nora indexes: where to reach it, how deep to wait for
// finality, and which tokens to track. It is plain data; how it is loaded
// (YAML, vault, ...) is an infrastructure concern.
type Chain struct {
	Name          string
	ChainID       int64
	RPC           RPC
	Confirmations int
	NetworkType   NetworkType
	Tokens        []Token
}

// TokenBySymbol looks a configured token up by its symbol.
func (c Chain) TokenBySymbol(symbol string) (*Token, bool) {
	for i := range c.Tokens {
		if c.Tokens[i].Symbol == symbol {
			return &c.Tokens[i], true
		}
	}
	return nil, false
}

// ChainByID finds a chain by its id across a registry.
func ChainByID(chains map[string]Chain, chainID int64) (Chain, string, bool) {
	for name, c := range chains {
		if c.ChainID == chainID {
			return c, name, true
		}
	}
	return Chain{}, "", false
}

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
func ValidateChains(chains map[string]Chain) error {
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
		case EVM:
			if ch.ChainID >= consts.NonEVMChainIDMin && ch.ChainID <= consts.NonEVMChainIDMax {
				fail("EVM chain_id %d is inside the range reserved for non-EVM chains (%d-%d)",
					ch.ChainID, consts.NonEVMChainIDMin, consts.NonEVMChainIDMax)
			}
		case SVM, Stellar:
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

func validateToken(network NetworkType, tok Token) []error {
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
	case EVM:
		if !common.IsHexAddress(tok.Address) {
			errs = append(errs, fmt.Errorf("address %q is not a valid EVM address", tok.Address))
		}
		if tok.EventAddress != "" && !common.IsHexAddress(tok.EventAddress) {
			errs = append(errs, fmt.Errorf("event_address %q is not a valid EVM address", tok.EventAddress))
		}
	case SVM:
		if !IsSolanaAddress(tok.Address) {
			errs = append(errs, fmt.Errorf("address %q is not a valid Solana mint", tok.Address))
		}
	case Stellar:
		if !IsStellarAccount(tok.Address) {
			errs = append(errs, fmt.Errorf("address %q is not a valid Stellar issuer account", tok.Address))
		}
	}
	if network != EVM && (tok.EventAddress != "" || tok.EventDecimals != 0) {
		errs = append(errs, errors.New("event_address/event_decimals are only supported on EVM chains"))
	}
	return errs
}

// ChainIDMigration renames the persisted state of a chain whose id changed.
type ChainIDMigration struct {
	From, To int64
	Network  NetworkType
}

// ChainIDMigrations lists every chain id that has been renamed.
var ChainIDMigrations = []ChainIDMigration{
	// Solana mainnet used 1, which is Ethereum mainnet's id.
	{From: consts.LegacyChainIDSolanaMainnet, To: consts.ChainIDSolanaMainnet, Network: SVM},
}

// ApplicableMigrations returns the migrations relevant to this set of chains: the new
// id is configured with the expected network type and the old id is not in use.
// A deployment that legitimately runs Ethereum mainnet (id 1) is therefore
// never touched.
func ApplicableMigrations(chains map[string]Chain) []ChainIDMigration {
	var out []ChainIDMigration
	for _, m := range ChainIDMigrations {
		var hasNew, hasOld bool
		for _, ch := range chains {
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
