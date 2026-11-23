package blockchain

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/config"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/logger"
)

// Stellar deposits work differently from EVM/SVM: exchanges and custodians
// normally share one deposit account and tell users apart by memo or by a
// muxed (M...) address. The watched set therefore holds deposit *accounts*
// (G...) and every event carries the Memo that routes it to a user.
//
// The listener polls Horizon's per-account payments endpoint. Operation ids
// are globally ordered 64-bit TOIDs (ledger<<32 | tx<<12 | op), so a single
// numeric cursor works for all accounts and fits the existing block cursor
// store. A closed ledger is final, so events are published as Confirmed and no
// confirmation tracker is needed.

var (
	// stellarPollInterval is about one ledger close.
	stellarPollInterval = 5 * time.Second
	// stellarPageSize is Horizon's maximum page size.
	stellarPageSize = 200
)

const (
	// maxSeenOps bounds the in-memory operation dedup set.
	maxSeenOps = 10000
	// maxStellarPages bounds the pages read per account in one cycle.
	maxStellarPages = 50
)

type StellarListener struct {
	chain   config.ChainConfig
	watched ports.AddressRegistry
	pub     ports.Publisher
	store   ports.BlockStore
	status  ports.StatusUpdater
	http    *http.Client

	mu     sync.Mutex
	cursor uint64 // TOID of the last operation (or ledger boundary) fully processed
	dirty  bool
	seen   map[uint64]struct{}
}

func NewStellarListener(chain config.ChainConfig, watched ports.AddressRegistry, pub ports.Publisher, store ports.BlockStore, status ports.StatusUpdater, _ bool) *StellarListener {
	return &StellarListener{
		chain:   chain,
		watched: watched,
		pub:     pub,
		store:   store,
		status:  status,
		http:    &http.Client{Timeout: 15 * time.Second},
		seen:    make(map[uint64]struct{}),
	}
}

var _ ports.ChainListener = (*StellarListener)(nil)

func (s *StellarListener) getCursor() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursor
}

func (s *StellarListener) setCursor(c uint64) {
	s.mu.Lock()
	s.cursor = c
	s.dirty = true
	s.mu.Unlock()
}

func (s *StellarListener) hasSeen(id uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.seen[id]
	return ok
}

func (s *StellarListener) markSeen(id uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.seen) >= maxSeenOps {
		s.seen = make(map[uint64]struct{}, maxSeenOps)
	}
	s.seen[id] = struct{}{}
}

func (s *StellarListener) flushIfDirty(ctx context.Context) {
	s.mu.Lock()
	if !s.dirty {
		s.mu.Unlock()
		return
	}
	cur := s.cursor
	s.dirty = false
	s.mu.Unlock()

	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.store.SaveLastBlock(saveCtx, s.chain.ChainID, cur); err != nil {
		s.mu.Lock()
		s.dirty = true
		s.mu.Unlock()
		logger.Warn("stellar: flush cursor failed", "chain_id", s.chain.ChainID, "error", err)
	}
}

func (s *StellarListener) Start(ctx context.Context) error {
	logger.Info("stellar listener starting", "event", "listener_init", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "network_type", "stellar")

	lb, err := s.store.LoadLastBlock(ctx, s.chain.ChainID)
	if err != nil {
		logger.Warn("stellar: failed to load cursor", "chain", s.chain.Name, "error", err)
	}
	if lb > 0 {
		s.setCursor(lb)
		s.flushIfDirty(ctx) // loaded value is already persisted; don't rewrite it needlessly
		logger.Info("stellar: loaded cursor from redis", "chain", s.chain.Name, "ledger", lb>>32)
	}

	ticker := time.NewTicker(stellarPollInterval)
	defer ticker.Stop()
	flushTicker := time.NewTicker(flushInterval)
	defer flushTicker.Stop()

	s.pollAndReport(ctx)
	for {
		select {
		case <-ctx.Done():
			s.flushIfDirty(ctx)
			return nil
		case <-ticker.C:
			s.pollAndReport(ctx)
		case <-flushTicker.C:
			s.flushIfDirty(ctx)
		}
	}
}

func (s *StellarListener) pollAndReport(ctx context.Context) {
	if err := s.poll(ctx); err != nil && ctx.Err() == nil {
		logger.Error("stellar poll failed", "event", "poll_error", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "error", err)
		if s.status != nil {
			s.status.SetError(s.chain.ChainID, err.Error())
		}
	}
}

// poll reads every payment newer than the cursor for all watched accounts and
// advances the cursor only if every account was read successfully.
func (s *StellarListener) poll(ctx context.Context) error {
	head, err := s.headLedger(ctx)
	if err != nil {
		return fmt.Errorf("head ledger: %w", err)
	}

	cursor := s.getCursor()
	if cursor == 0 {
		// Fresh listener: start at the end of the current ledger, no backfill.
		cursor = ledgerEnd(head)
		s.setCursor(cursor)
		s.flushIfDirty(ctx)
		logger.Info("stellar: initialized", "event", "cursor_init", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "ledger", head)
		if s.status != nil {
			s.status.SetScanning(s.chain.ChainID, head, head)
		}
		return nil
	}

	accounts, err := s.watchedAccounts(ctx)
	if err != nil {
		return fmt.Errorf("list addresses: %w", err)
	}

	watchedSet := make(map[string]struct{}, len(accounts))
	for _, a := range accounts {
		watchedSet[a] = struct{}{}
	}

	newCursor := cursor
	failed := 0
	for _, acct := range accounts {
		maxID, err := s.pollAccount(ctx, acct, cursor, watchedSet)
		if err != nil {
			failed++
			logger.Warn("stellar: account poll failed", "event", "account_poll_error", "chain", s.chain.Name, "account", acct, "error", err)
		}
		if maxID > newCursor {
			newCursor = maxID
		}
	}

	// Everything up to the end of the head ledger has been seen once all
	// accounts read cleanly (Horizon ingests whole ledgers atomically).
	if failed == 0 {
		if end := ledgerEnd(head); end > newCursor {
			newCursor = end
		}
		if newCursor > cursor {
			s.setCursor(newCursor)
		}
	}

	if s.status != nil {
		s.status.SetScanning(s.chain.ChainID, head, s.getCursor()>>32)
	}
	return nil
}

// ledgerEnd is the highest TOID that can belong to ledger seq.
func ledgerEnd(seq uint64) uint64 { return (seq+1)<<32 - 1 }

// watchedAccounts returns the valid Stellar account ids in the watch list.
func (s *StellarListener) watchedAccounts(ctx context.Context) ([]string, error) {
	addrs, err := s.watched.ListAddresses(ctx, s.chain.ChainID)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		if !domain.IsStellarAccount(a) {
			logger.Warn("invalid watched address", "event", "invalid_address", "chain", s.chain.Name, "addr", a)
			continue
		}
		out = append(out, a)
	}
	return out, nil
}

// pollAccount emits all new payments of one account and returns the highest
// operation id it read (even if it matched nothing), so idle ledgers still
// move the cursor forward.
func (s *StellarListener) pollAccount(ctx context.Context, account string, cursor uint64, watchedSet map[string]struct{}) (uint64, error) {
	var maxID uint64
	page := strconv.FormatUint(cursor, 10)
	for i := 0; i < maxStellarPages; i++ {
		q := url.Values{}
		q.Set("order", "asc")
		q.Set("limit", strconv.Itoa(stellarPageSize))
		q.Set("cursor", page)
		q.Set("join", "transactions")
		q.Set("include_failed", "false")

		var resp horizonPage
		if err := s.getJSON(ctx, "/accounts/"+account+"/payments?"+q.Encode(), &resp); err != nil {
			return maxID, err
		}

		for _, op := range resp.Embedded.Records {
			id, err := strconv.ParseUint(op.PagingToken, 10, 64)
			if err != nil {
				return maxID, fmt.Errorf("bad paging token %q: %w", op.PagingToken, err)
			}
			if s.hasSeen(id) {
				if id > maxID {
					maxID = id
				}
				continue
			}
			if ev, ok := s.toEvent(op, id, watchedSet); ok {
				s.emit(ctx, ev)
			}
			s.markSeen(id)
			if id > maxID {
				maxID = id
			}
		}

		if len(resp.Embedded.Records) < stellarPageSize {
			return maxID, nil
		}
		page = resp.Embedded.Records[len(resp.Embedded.Records)-1].PagingToken
	}
	return maxID, nil
}

func (s *StellarListener) emit(ctx context.Context, ev domain.TransferEvent) {
	logger.Info("transfer detected",
		"event", "transfer_detected",
		"chain", s.chain.Name, "chain_id", s.chain.ChainID, "network_type", "stellar",
		"direction", string(ev.Direction), "tx", ev.TxHash, "ledger", ev.BlockNum,
		"from", string(ev.From), "to", string(ev.To), "amount", ev.Amount.String(), "memo", ev.Memo,
	)
	// Ledgers are final once closed, so there is no pending state to track.
	if err := s.pub.Publish(ctx, ev); err != nil {
		logger.Error("publish failed", "event", "publish_error", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "tx", ev.TxHash, "error", err)
	}
}

// toEvent converts a Horizon operation into a transfer event if it moves a
// configured token to or from a watched account.
func (s *StellarListener) toEvent(op horizonOp, id uint64, watchedSet map[string]struct{}) (domain.TransferEvent, bool) {
	switch op.Type {
	case "payment", "path_payment_strict_receive", "path_payment_strict_send":
	default:
		return domain.TransferEvent{}, false
	}
	if !op.TransactionSuccessful && op.Transaction != nil && !op.Transaction.Successful {
		return domain.TransferEvent{}, false
	}

	tok, ok := s.tokenFor(op.AssetCode, op.AssetIssuer)
	if !ok {
		return domain.TransferEvent{}, false
	}

	amount, ok := parseStellarAmount(op.Amount, tok.Decimals)
	if !ok || amount.Sign() == 0 {
		return domain.TransferEvent{}, false
	}

	_, toWatched := watchedSet[op.To]
	_, fromWatched := watchedSet[op.From]
	if !toWatched && !fromWatched {
		return domain.TransferEvent{}, false
	}
	direction := domain.Outgoing
	if toWatched {
		direction = domain.Incoming
	}

	ts := time.Now()
	if t, err := time.Parse(time.RFC3339, op.CreatedAt); err == nil {
		ts = t
	}
	var ledger uint64 = id >> 32
	if op.Transaction != nil && op.Transaction.Ledger != 0 {
		ledger = op.Transaction.Ledger
	}

	return domain.TransferEvent{
		TxHash:    op.TransactionHash,
		LogIndex:  uint(id & 0xFFF), // operation index within its transaction
		ChainID:   s.chain.ChainID,
		Token:     domain.Address(tok.Address),
		From:      domain.Address(op.From),
		To:        domain.Address(op.To),
		Amount:    amount,
		BlockNum:  ledger,
		Memo:      routingMemo(op),
		Direction: direction,
		Status:    domain.Confirmed,
		Timestamp: ts,
	}, true
}

func (s *StellarListener) tokenFor(code, issuer string) (domain.Token, bool) {
	for _, tok := range s.chain.Tokens {
		if tok.Symbol == code && tok.Address == issuer {
			return tok, true
		}
	}
	return domain.Token{}, false
}

// routingMemo returns what identifies the user a payment belongs to: the muxed
// id of the destination if it has one, otherwise the transaction memo.
func routingMemo(op horizonOp) string {
	if op.ToMuxedID != "" {
		return string(op.ToMuxedID)
	}
	if op.Transaction == nil || op.Transaction.MemoType == "" || op.Transaction.MemoType == "none" {
		return ""
	}
	return op.Transaction.Memo
}

// parseStellarAmount converts Horizon's decimal string ("12.3400000") to base
// units for the given number of decimals, without floating point.
func parseStellarAmount(s string, decimals int) (*big.Int, bool) {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, "-") {
		return nil, false
	}
	whole, frac, _ := strings.Cut(s, ".")
	if len(frac) > decimals {
		frac = frac[:decimals]
	}
	frac += strings.Repeat("0", decimals-len(frac))
	v, ok := new(big.Int).SetString(whole+frac, 10)
	if !ok {
		return nil, false
	}
	return v, true
}

// --- Horizon transport -------------------------------------------------------

type horizonPage struct {
	Embedded struct {
		Records []horizonOp `json:"records"`
	} `json:"_embedded"`
}

type horizonOp struct {
	PagingToken           string     `json:"paging_token"`
	Type                  string     `json:"type"`
	TransactionSuccessful bool       `json:"transaction_successful"`
	TransactionHash       string     `json:"transaction_hash"`
	CreatedAt             string     `json:"created_at"`
	AssetCode             string     `json:"asset_code"`
	AssetIssuer           string     `json:"asset_issuer"`
	From                  string     `json:"from"`
	To                    string     `json:"to"`
	Amount                string     `json:"amount"`
	ToMuxedID             flexString `json:"to_muxed_id"`
	Transaction           *horizonTx `json:"transaction"`
}

type horizonTx struct {
	Successful bool   `json:"successful"`
	Ledger     uint64 `json:"ledger"`
	MemoType   string `json:"memo_type"`
	Memo       string `json:"memo"`
}

// flexString decodes a JSON string or number into a string (Horizon sends
// 64-bit muxed ids as strings, but be lenient).
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flexString(s)
		return nil
	}
	*f = flexString(strings.TrimSpace(string(b)))
	return nil
}

func (s *StellarListener) getJSON(ctx context.Context, path string, out any) error {
	base := strings.TrimRight(s.chain.RPC.HTTP, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		snippet := string(body)
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return fmt.Errorf("horizon %s: status %d: %s", path, resp.StatusCode, snippet)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("horizon %s: decode: %w", path, err)
	}
	return nil
}

func (s *StellarListener) headLedger(ctx context.Context) (uint64, error) {
	var resp struct {
		Embedded struct {
			Records []struct {
				Sequence uint64 `json:"sequence"`
			} `json:"records"`
		} `json:"_embedded"`
	}
	if err := s.getJSON(ctx, "/ledgers?order=desc&limit=1", &resp); err != nil {
		return 0, err
	}
	if len(resp.Embedded.Records) == 0 {
		return 0, fmt.Errorf("horizon returned no ledgers")
	}
	return resp.Embedded.Records[0].Sequence, nil
}
