package blockchain

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
)

type stellarVerifier struct{ chain domain.Chain }

func (v *stellarVerifier) Verify(ctx context.Context) []ports.Check {
	r := &report{chain: v.chain}
	cctx, cancel := withTimeout(ctx)
	defer cancel()

	var root struct {
		Passphrase string `json:"network_passphrase"`
		Ledger     uint64 `json:"core_latest_ledger"`
		History    uint64 `json:"history_latest_ledger"`
	}
	if err := v.get(cctx, "/", &root); err != nil {
		r.failErr("rpc", "cannot reach Horizon", err)
		return r.checks
	}

	head := root.Ledger
	if head == 0 {
		head = root.History
	}
	r.ok("head", "ledger %d", head)

	// Stellar identifies its network by passphrase: a testnet id pointed at a mainnet
	// Horizon (or the reverse) would watch the wrong ledger entirely.
	want, known := domain.StellarPassphrase(v.chain.ChainID)
	switch {
	case !known:
		r.warn("network", "chain id %d has no known passphrase; Horizon says %q", v.chain.ChainID, root.Passphrase)
	case root.Passphrase != want:
		r.fail("network", "Horizon is on %q but chain id %d expects %q", root.Passphrase, v.chain.ChainID, want)
	default:
		r.ok("network", "%s", root.Passphrase)
	}

	for _, tok := range v.chain.Tokens {
		v.checkToken(cctx, r, tok)
	}

	if v.chain.RPC.WSS != "" {
		r.warn("websocket", "ignored: the Stellar listener polls Horizon")
	}
	return r.checks
}

func (v *stellarVerifier) checkToken(ctx context.Context, r *report, tok domain.Token) {
	name := tokenName(tok)
	if !domain.IsStellarAccount(tok.Address) {
		r.fail(name, "%q is not a valid Stellar issuer account", tok.Address)
		return
	}
	if tok.Decimals != 7 {
		r.fail(name+" decimals", "Stellar assets always have 7 decimal places but the config says %d", tok.Decimals)
	}

	q := url.Values{"asset_code": {tok.Symbol}, "asset_issuer": {tok.Address}}
	var assets struct {
		Embedded struct {
			Records []struct {
				// accounts.authorized is the holder count (older Horizons used num_accounts).
				Accounts struct {
					Authorized int `json:"authorized"`
				} `json:"accounts"`
				NumAccounts int `json:"num_accounts"`
			} `json:"records"`
		} `json:"_embedded"`
	}
	if err := v.get(ctx, "/assets?"+q.Encode(), &assets); err != nil {
		r.failErr(name, "cannot look the asset up", err)
		return
	}
	if len(assets.Embedded.Records) == 0 {
		r.fail(name, "no asset %s issued by %s on this network: wrong issuer or wrong network", tok.Symbol, tok.Address)
		return
	}
	rec := assets.Embedded.Records[0]
	holders := rec.Accounts.Authorized
	if holders == 0 {
		holders = rec.NumAccounts
	}
	r.ok(name, "%s issued by %s (%d holders)", tok.Symbol, tok.Address, holders)
}

func (v *stellarVerifier) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(v.chain.RPC.HTTP, "/")+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.Unmarshal(body, out)
}
