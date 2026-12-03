package blockchain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"sync"
	"time"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"
	"github.com/gagliardetto/solana-go/rpc/jsonrpc"
	"github.com/gagliardetto/solana-go/rpc/ws"

	"github.com/LoopRail/nora/internal/consts"
	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/logger"
)

const svmPollInterval = consts.SVMPollInterval

var confirmationStatusFinalized = rpc.ConfirmationStatusType("finalized")

// maxSeenSigs bounds the in-memory signature dedup set. It is only a cache
// to avoid refetching transactions; correctness comes from slot tracking.
const maxSeenSigs = 10000

// Intervals are variables so tests can shrink them.
var (
	// svmReconcileInterval is how often WS subscriptions are synced with the
	// watched-address set.
	svmReconcileInterval = 15 * time.Second
	// svmCatchUpInterval is how often a WS-mode listener re-scans signatures
	// to cover missed messages, failed fetches and reconnect gaps.
	svmCatchUpInterval = 30 * time.Second
	// rpcRetryBackoff is the base delay between rate-limited fetch retries.
	rpcRetryBackoff = 500 * time.Millisecond
)

const (
	// maxRetryAttempts bounds how often a failed WS fetch is retried.
	maxRetryAttempts = 10
	// sigPageSize / maxSigPages bound one catch-up scan of a token account.
	sigPageSize = 100
	maxSigPages = 5
)

// sigFetchDelay spaces transaction fetches to stay under public RPC rate limits.
var sigFetchDelay = 100 * time.Millisecond

type retryEntry struct {
	slot     uint64
	attempts int
}

type SVMListener struct {
	chain   domain.Chain
	watched ports.AddressRegistry
	pub     ports.Publisher
	store   ports.BlockStore
	status  ports.StatusUpdater

	mu       sync.Mutex
	lastSlot uint64
	dirty    bool
	seenSigs map[string]struct{}
	retry    map[solana.Signature]*retryEntry
}

func NewSVMListener(chain domain.Chain, watched ports.AddressRegistry, pub ports.Publisher, store ports.BlockStore, status ports.StatusUpdater) *SVMListener {
	return &SVMListener{
		chain:    chain,
		watched:  watched,
		pub:      pub,
		store:    store,
		status:   status,
		seenSigs: make(map[string]struct{}),
		retry:    make(map[solana.Signature]*retryEntry),
	}
}

func (s *SVMListener) setLastSlot(slot uint64) {
	s.mu.Lock()
	s.lastSlot = slot
	s.dirty = true
	s.mu.Unlock()
}

func (s *SVMListener) getLastSlot() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastSlot
}

func (s *SVMListener) hasSeen(sig string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.seenSigs[sig]
	return ok
}

// markSeen records a fully processed signature. Call it only after the
// transaction was handled so transient failures are retried.
func (s *SVMListener) markSeen(sig string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.seenSigs) >= maxSeenSigs {
		s.seenSigs = make(map[string]struct{}, maxSeenSigs)
	}
	s.seenSigs[sig] = struct{}{}
}

func (s *SVMListener) flushIfDirty(ctx context.Context) {
	s.mu.Lock()
	if !s.dirty {
		s.mu.Unlock()
		return
	}
	slot := s.lastSlot
	s.dirty = false
	s.mu.Unlock()

	// ctx is usually already cancelled on the shutdown flush, so detach it.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.store.SaveLastBlock(saveCtx, s.chain.ChainID, slot); err != nil {
		s.mu.Lock()
		s.dirty = true
		s.mu.Unlock()
		logger.Warn("svm: flush slot failed", "chain_id", s.chain.ChainID, "error", err)
	}
}

func (s *SVMListener) Start(ctx context.Context) error {
	logger.Info("svm listener starting", "event", "listener_init", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "network_type", "svm")

	// Load last slot from Redis once at startup
	lb, err := s.store.LoadLastBlock(ctx, s.chain.ChainID)
	if err != nil {
		logger.Warn("svm: failed to load last slot", "chain", s.chain.Name, "error", err)
	}
	if lb > 0 {
		s.setLastSlot(lb)
		logger.Info("svm: loaded last slot from redis", "chain", s.chain.Name, "slot", lb)
	}

	wsRPC := s.chain.RPC.WSS
	if wsRPC != "" {
		return s.startWSWithReconnect(ctx, wsRPC)
	}

	logger.Info("svm: no wss configured, using poll mode", "event", "poll_mode", "chain", s.chain.Name)
	return s.runPollLoop(ctx)
}

func (s *SVMListener) startWSWithReconnect(ctx context.Context, wsRPC string) error {
	backoff := wsInitialBackoff
	const maxBackoff = 30 * time.Second

	for {
		if ctx.Err() != nil {
			return nil
		}

		logger.Info("svm: connecting ws", "event", "ws_connecting", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "rpc", domain.RedactURL(wsRPC))

		started := time.Now()
		err := s.runWS(ctx, wsRPC)
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(started) > wsHealthyAfter {
			backoff = wsInitialBackoff
		}

		reason := scrub(err.Error(), s.chain) // dial errors can echo the URL, and with it an API key
		logger.Warn("svm: ws disconnected, reconnecting", "event", "ws_disconnect", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "error", reason)

		if s.status != nil {
			s.status.SetError(s.chain.ChainID, "ws disconnected: "+reason)
		}

		// A dead WebSocket must cost latency, not correctness: keep scanning over HTTP
		// while waiting to reconnect.
		if !s.scanWhileWaiting(ctx, backoff) {
			return nil
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

// scanWhileWaiting keeps scanning signatures over HTTP for d (the reconnect
// backoff). It reports false if ctx ended first.
func (s *SVMListener) scanWhileWaiting(ctx context.Context, d time.Duration) bool {
	client := rpc.New(s.chain.RPC.HTTP)
	wait := time.NewTimer(d)
	defer wait.Stop()
	tick := time.NewTicker(svmCatchUpInterval)
	defer tick.Stop()

	scan := func() {
		s.scan(ctx, client)
		s.flushIfDirty(ctx)
	}
	scan()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-wait.C:
			return true
		case <-tick.C:
			scan()
		}
	}
}

// wsSub is one per-token-account log subscription and its pump's lifetime.
type wsSub struct {
	sub    *ws.LogSubscription
	cancel context.CancelFunc
}

// runWS keeps one logs subscription per watched token account (instead of
// every USDC transaction on the chain), syncs them with the watched set, and
// periodically runs a signature scan that covers reconnect gaps, missed
// messages and failed fetches. The scan owns the persisted slot cursor.
func (s *SVMListener) runWS(ctx context.Context, wsRPC string) error {
	wsClient, err := ws.Connect(ctx, wsRPC)
	if err != nil {
		return fmt.Errorf("ws dial: %w", err)
	}
	defer wsClient.Close()

	mint, err := s.usdcMint()
	if err != nil {
		return fmt.Errorf("usdc mint: %w", err)
	}
	client := rpc.New(s.chain.RPC.HTTP)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	msgCh := make(chan *ws.LogResult, 256)
	errCh := make(chan error, 1)
	subs := make(map[string]*wsSub)
	defer func() {
		for _, w := range subs {
			w.cancel()
			w.sub.Unsubscribe()
		}
	}()

	var atas map[string]string

	// reconcile syncs subscriptions with the watched set; it reports whether
	// any subscription was added.
	reconcile := func() (bool, error) {
		cur, err := s.watchedATAs(runCtx, mint)
		if err != nil {
			return false, fmt.Errorf("list addresses: %w", err)
		}
		atas = cur

		added := false
		for ataStr := range cur {
			if _, ok := subs[ataStr]; ok {
				continue
			}
			sub, err := wsClient.LogsSubscribeMentions(solana.MustPublicKeyFromBase58(ataStr), rpc.CommitmentConfirmed)
			if err != nil {
				return added, fmt.Errorf("ws subscribe: %w", err)
			}
			subCtx, subCancel := context.WithCancel(runCtx)
			subs[ataStr] = &wsSub{sub: sub, cancel: subCancel}
			go pumpLogs(subCtx, sub, msgCh, errCh)
			added = true
			logger.Info("svm: ws subscribed", "event", "ws_subscribed", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "ata", ataStr)
		}
		for ataStr, w := range subs {
			if _, ok := cur[ataStr]; !ok {
				w.cancel()
				w.sub.Unsubscribe()
				delete(subs, ataStr)
				logger.Info("svm: ws unsubscribed", "event", "ws_unsubscribed", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "ata", ataStr)
			}
		}
		return added, nil
	}

	if _, err := reconcile(); err != nil {
		return err
	}
	// Scan after subscribing so nothing between the two is missed.
	s.scan(runCtx, client)

	reconcileT := time.NewTicker(svmReconcileInterval)
	defer reconcileT.Stop()
	catchUpT := time.NewTicker(svmCatchUpInterval)
	defer catchUpT.Stop()
	flushT := time.NewTicker(flushInterval)
	defer flushT.Stop()

	for {
		select {
		case <-ctx.Done():
			s.flushIfDirty(ctx)
			return nil
		case err := <-errCh:
			s.flushIfDirty(ctx)
			return fmt.Errorf("ws recv: %w", err)
		case res := <-msgCh:
			s.handleWSLog(runCtx, client, res, mint, atas)
		case <-reconcileT.C:
			added, err := reconcile()
			if err != nil {
				logger.Warn("svm: ws reconcile failed", "chain", s.chain.Name, "error", err)
				continue
			}
			if added {
				s.scan(runCtx, client)
			}
		case <-catchUpT.C:
			s.scan(runCtx, client)
		case <-flushT.C:
			s.flushIfDirty(ctx)
		}
	}
}

// pumpLogs forwards one subscription's messages until its context ends.
func pumpLogs(ctx context.Context, sub *ws.LogSubscription, out chan<- *ws.LogResult, errCh chan<- error) {
	for {
		res, err := sub.Recv(ctx)
		if err != nil {
			if ctx.Err() == nil {
				select {
				case errCh <- err:
				default:
				}
			}
			return
		}
		select {
		case out <- res:
		case <-ctx.Done():
			return
		}
	}
}

// scan runs one signature scan and reports problems without failing the caller.
func (s *SVMListener) scan(ctx context.Context, client *rpc.Client) {
	_, _ = s.pollAndReport(ctx, client)
}

func (s *SVMListener) handleWSLog(ctx context.Context, client *rpc.Client, logResult *ws.LogResult, mint solana.PublicKey, atas map[string]string) {
	if logResult.Value.Err != nil || len(atas) == 0 {
		return
	}

	sig := logResult.Value.Signature
	if s.hasSeen(sig.String()) {
		return
	}

	slot := logResult.Context.Slot
	if _, err := s.processSig(ctx, client, sig, slot, domain.Pending, mint, atas); err != nil {
		// Not marked seen; the next scan retries it and holds the cursor back.
		s.recordFailure(sig, slot)
		logger.Warn("svm ws: fetch tx failed", "chain", s.chain.Name, "sig", sig.String(), "error", err)
	}
}

// processSig fetches one transaction, emits its transfers and marks it seen.
// It returns the number of transfers emitted.
func (s *SVMListener) processSig(ctx context.Context, client *rpc.Client, sig solana.Signature, slot uint64, status domain.EventStatus, mint solana.PublicKey, atas map[string]string) (int, error) {
	parsed, err := s.fetchParsed(ctx, client, sig)
	if err != nil {
		return 0, err
	}
	sigStr := sig.String()
	events := parseTransfers(parsed, mint, atas, s.chain.ChainID, sigStr, slot, status)
	for _, event := range events {
		s.emit(ctx, event)
	}
	s.markSeen(sigStr)
	s.clearRetry(sig)
	return len(events), nil
}

func (s *SVMListener) recordFailure(sig solana.Signature, slot uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.retry[sig]; !ok {
		s.retry[sig] = &retryEntry{slot: slot}
	}
}

func (s *SVMListener) clearRetry(sig solana.Signature) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.retry, sig)
}

// retryFailed re-processes signatures whose fetch failed earlier and returns
// how many are still outstanding. Entries are dropped after maxRetryAttempts.
func (s *SVMListener) retryFailed(ctx context.Context, client *rpc.Client, mint solana.PublicKey, atas map[string]string) int {
	s.mu.Lock()
	pending := make(map[solana.Signature]uint64, len(s.retry))
	for sig, e := range s.retry {
		pending[sig] = e.slot
	}
	s.mu.Unlock()

	for sig, slot := range pending {
		if ctx.Err() != nil {
			break
		}
		if _, err := s.processSig(ctx, client, sig, slot, domain.Pending, mint, atas); err == nil {
			continue
		}
		s.mu.Lock()
		if e, ok := s.retry[sig]; ok {
			e.attempts++
			if e.attempts >= maxRetryAttempts {
				delete(s.retry, sig)
				logger.Error("svm: giving up on transaction", "event", "retry_exhausted", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "sig", sig.String())
			}
		}
		s.mu.Unlock()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.retry)
}

// emit logs, persists (if pending) and publishes a detected transfer.
func (s *SVMListener) emit(ctx context.Context, event domain.TransferEvent) {
	logger.Info("transfer detected",
		"event", "transfer_detected",
		"chain", s.chain.Name, "chain_id", s.chain.ChainID, "network_type", "svm",
		"direction", string(event.Direction), "tx", event.TxHash, "slot", event.BlockNum,
		"from", string(event.From), "to", string(event.To), "amount", event.Amount.String(),
	)

	// Only pending events need tracking for later confirmation.
	if event.Status == domain.Pending {
		if err := s.store.SavePending(ctx, s.chain.ChainID, event); err != nil {
			logger.Error("save pending failed", "event", "save_error", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "tx", event.TxHash, "error", err)
		}
	}

	if err := s.pub.Publish(ctx, event); err != nil {
		logger.Error("publish failed", "event", "publish_error", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "tx", event.TxHash, "error", err)
	}
}

// watchedATAs maps the USDC associated token account of every watched wallet
// to that wallet's address. SPL transfers reference token accounts, not
// wallets, so matching must happen on this set.
func (s *SVMListener) watchedATAs(ctx context.Context, mint solana.PublicKey) (map[string]string, error) {
	addrs, err := s.watched.ListAddresses(ctx, s.chain.ChainID)
	if err != nil {
		return nil, err
	}
	atas := make(map[string]string, len(addrs))
	for _, a := range addrs {
		owner, err := solana.PublicKeyFromBase58(a)
		if err != nil {
			logger.Warn("invalid watched address", "event", "invalid_address", "chain", s.chain.Name, "addr", a, "error", err)
			continue
		}
		ata, err := getAssociatedTokenAddress(mint, owner)
		if err != nil {
			logger.Warn("ata derivation failed", "chain", s.chain.Name, "addr", a, "error", err)
			continue
		}
		atas[ata.String()] = a
	}
	return atas, nil
}

// fetchParsed fetches a parsed transaction, retrying on rate limits.
func (s *SVMListener) fetchParsed(ctx context.Context, client *rpc.Client, sig solana.Signature) (*rpc.GetParsedTransactionResult, error) {
	maxVer := uint64(0)
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(rpcRetryBackoff * time.Duration(1<<uint(attempt-1))):
			}
		}
		parsed, err := client.GetParsedTransaction(ctx, sig, &rpc.GetParsedTransactionOpts{
			Commitment:                     rpc.CommitmentConfirmed,
			MaxSupportedTransactionVersion: &maxVer,
		})
		if err == nil {
			return parsed, nil
		}
		if !isRateLimited(err) {
			return nil, fmt.Errorf("get parsed tx: %w", err)
		}
		lastErr = err
		logger.Warn("rpc rate limited, retrying", "event", "rpc_rate_limit", "chain", s.chain.Name, "attempt", attempt+1)
	}
	return nil, fmt.Errorf("get parsed tx after retries: %w", lastErr)
}

// instructionInfo extracts the type and info of a parsed SPL Token instruction.
func instructionInfo(inst *rpc.ParsedInstruction) (string, map[string]any, bool) {
	if inst == nil || inst.ProgramId != solana.TokenProgramID || inst.Parsed == nil {
		return "", nil, false
	}
	raw, err := json.Marshal(inst.Parsed)
	if err != nil {
		return "", nil, false
	}
	var ix struct {
		Info map[string]any `json:"info"`
		Type string         `json:"type"`
	}
	if err := json.Unmarshal(raw, &ix); err != nil {
		return "", nil, false
	}
	return ix.Type, ix.Info, true
}

// parseTransfers extracts every USDC transfer touching a watched token
// account (top-level and inner instructions). atas maps watched token
// accounts to their owner wallet. For a watched side, From/To is the owner
// wallet; for the counterparty it is the authority (sender) or token account
// (receiver). Each event gets a distinct LogIndex within the transaction.
func parseTransfers(parsed *rpc.GetParsedTransactionResult, mint solana.PublicKey, atas map[string]string, chainID int64, sig string, slot uint64, status domain.EventStatus) []domain.TransferEvent {
	if parsed == nil || parsed.Transaction == nil || parsed.Meta == nil || parsed.Meta.Err != nil {
		return nil
	}

	var insts []*rpc.ParsedInstruction
	insts = append(insts, parsed.Transaction.Message.Instructions...)
	for _, inner := range parsed.Meta.InnerInstructions {
		insts = append(insts, inner.Instructions...)
	}

	var events []domain.TransferEvent
	for _, inst := range insts {
		ixType, info, ok := instructionInfo(inst)
		if !ok || (ixType != "transfer" && ixType != "transferChecked") {
			continue
		}

		if ixType == "transferChecked" {
			if m, _ := info["mint"].(string); m != "" && m != mint.String() {
				continue
			}
		}

		src, _ := info["source"].(string)
		dst, _ := info["destination"].(string)
		if src == "" || dst == "" {
			continue
		}

		srcOwner, srcWatched := atas[src]
		dstOwner, dstWatched := atas[dst]
		if !srcWatched && !dstWatched {
			continue
		}

		amount := parseTokenAmount(info)
		if amount == 0 {
			continue
		}

		from, to := src, dst
		if srcWatched {
			from = srcOwner
		} else if auth, _ := info["authority"].(string); auth != "" {
			from = auth
		}
		if dstWatched {
			to = dstOwner
		}

		direction := domain.Outgoing
		if dstWatched {
			direction = domain.Incoming
		}

		events = append(events, domain.TransferEvent{
			TxHash:    sig,
			LogIndex:  uint(len(events)),
			ChainID:   chainID,
			Token:     domain.Address(mint.String()),
			From:      domain.Address(from),
			To:        domain.Address(to),
			Amount:    new(big.Int).SetUint64(amount),
			BlockNum:  slot,
			Direction: direction,
			Status:    status,
			Timestamp: time.Now(),
		})
	}
	return events
}

func (s *SVMListener) runPollLoop(ctx context.Context) error {
	logger.Info("svm: poll mode active", "event", "poll_active", "chain", s.chain.Name, "chain_id", s.chain.ChainID)

	client := rpc.New(s.chain.RPC.HTTP)

	idleInterval := 30 * time.Second
	activeInterval := svmPollInterval
	interval := idleInterval
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	flushTicker := time.NewTicker(flushInterval)
	defer flushTicker.Stop()

	// Scan once right away rather than waiting a full idle interval.
	if hasAddrs, _ := s.pollAndReport(ctx, client); hasAddrs {
		interval = activeInterval
		ticker.Reset(interval)
	}

	for {
		select {
		case <-ctx.Done():
			s.flushIfDirty(ctx)
			return nil
		case <-ticker.C:
			hasAddrs, _ := s.pollAndReport(ctx, client)
			newInterval := idleInterval
			if hasAddrs {
				newInterval = activeInterval
			}
			if newInterval != interval {
				interval = newInterval
				ticker.Reset(interval)
			}
		case <-flushTicker.C:
			s.flushIfDirty(ctx)
		}
	}
}

// poll runs one signature scan over all watched token accounts and advances
// the persisted slot cursor if everything succeeded. It reports whether any
// addresses are being watched.
// pollAndReport runs one scan, logging and recording any error.
func (s *SVMListener) pollAndReport(ctx context.Context, client *rpc.Client) (bool, error) {
	hasAddrs, err := s.poll(ctx, client)
	if err != nil && ctx.Err() == nil {
		logger.Error("svm poll failed", "event", "poll_error", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "error", err)
		if s.status != nil {
			s.status.SetError(s.chain.ChainID, err.Error())
		}
	}
	return hasAddrs, err
}

func (s *SVMListener) poll(ctx context.Context, client *rpc.Client) (bool, error) {
	mint, err := s.usdcMint()
	if err != nil {
		return false, fmt.Errorf("usdc mint: %w", err)
	}

	headSlot, err := client.GetSlot(ctx, rpc.CommitmentConfirmed)
	if err != nil {
		return false, fmt.Errorf("get slot: %w", err)
	}

	lastSlot := s.getLastSlot()
	if lastSlot == 0 && headSlot > 0 {
		s.setLastSlot(headSlot)
		s.flushIfDirty(ctx)
		logger.Info("svm: initialized", "event", "slot_init", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "slot", headSlot)
		lastSlot = headSlot
	}

	atas, err := s.watchedATAs(ctx, mint)
	if err != nil {
		return false, fmt.Errorf("list addresses: %w", err)
	}
	if len(atas) == 0 {
		if s.status != nil {
			s.status.SetScanning(s.chain.ChainID, headSlot, lastSlot)
		}
		return false, nil
	}

	logger.Debug("svm poll: scanning watched addresses", "event", "poll_scan", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "addresses", len(atas), "last_slot", lastSlot)

	outstanding := s.retryFailed(ctx, client, mint, atas)

	var totalSigs, totalDetected, totalFailed int
	for ataStr := range atas {
		ata := solana.MustPublicKeyFromBase58(ataStr)
		sigs, detected, failed, err := s.pollATA(ctx, client, ata, mint, atas, lastSlot)
		if err != nil {
			logger.Warn("poll ATA failed", "event", "ata_poll_error", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "ata", ataStr, "error", err)
			totalFailed++
			continue
		}
		totalSigs += sigs
		totalDetected += detected
		totalFailed += failed
	}

	if totalDetected > 0 || totalFailed > 0 {
		logger.Info("svm poll: summary", "event", "poll_summary", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "signatures", totalSigs, "detected", totalDetected, "failed", totalFailed)
	}

	// Only advance the cursor when everything was processed, otherwise the
	// failed transactions would fall behind it and never be retried.
	if totalFailed == 0 && outstanding == 0 && headSlot > lastSlot {
		s.setLastSlot(headSlot)
		lastSlot = headSlot
	}

	if s.status != nil {
		s.status.SetScanning(s.chain.ChainID, headSlot, lastSlot)
	}

	return true, nil
}

// pollATA scans signatures of one token account newer than lastSlot, paging
// backwards. It returns the signatures seen, transfers detected and fetches
// that failed.
func (s *SVMListener) pollATA(ctx context.Context, client *rpc.Client, ata, mint solana.PublicKey, atas map[string]string, lastSlot uint64) (int, int, int, error) {
	var sigs []*rpc.TransactionSignature
	var before solana.Signature
	reachedCursor := false
	for page := 0; page < maxSigPages; page++ {
		limit := sigPageSize
		batch, err := client.GetSignaturesForAddressWithOpts(ctx, ata, &rpc.GetSignaturesForAddressOpts{
			Commitment: rpc.CommitmentConfirmed,
			Limit:      &limit,
			Before:     before,
		})
		if err != nil {
			return 0, 0, 0, fmt.Errorf("get signatures: %w", err)
		}
		sigs = append(sigs, batch...)
		if len(batch) < limit || batch[len(batch)-1].Slot <= lastSlot {
			reachedCursor = true
			break
		}
		before = batch[len(batch)-1].Signature
	}
	if !reachedCursor {
		logger.Warn("svm: signature backlog exceeds scan window", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "ata", ata.String(), "scanned", len(sigs))
	}

	var detected, failed int
	for i := len(sigs) - 1; i >= 0; i-- {
		sig := sigs[i]
		sigStr := sig.Signature.String()

		if sig.Err != nil || sig.Slot <= lastSlot || s.hasSeen(sigStr) {
			continue
		}

		select {
		case <-ctx.Done():
			return len(sigs), detected, failed, ctx.Err()
		case <-time.After(sigFetchDelay):
		}

		status := domain.Pending
		if sig.ConfirmationStatus == confirmationStatusFinalized {
			status = domain.Confirmed
		}

		n, err := s.processSig(ctx, client, sig.Signature, sig.Slot, status, mint, atas)
		if err != nil {
			logger.Warn("fetch tx failed", "event", "fetch_tx_error", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "sig", sigStr, "error", err)
			failed++
			continue
		}
		detected += n
	}

	return len(sigs), detected, failed, nil
}

func parseTokenAmount(info map[string]any) uint64 {
	if ta, ok := info["tokenAmount"].(map[string]interface{}); ok {
		if raw, ok := ta["amount"].(string); ok {
			v, _ := strconv.ParseUint(raw, 10, 64)
			return v
		}
		if ui, ok := ta["uiAmount"].(float64); ok {
			return uint64(ui)
		}
	}
	if raw, ok := info["amount"].(string); ok {
		v, _ := strconv.ParseUint(raw, 10, 64)
		return v
	}
	return 0
}

func (s *SVMListener) usdcMint() (solana.PublicKey, error) {
	for _, tok := range s.chain.Tokens {
		if tok.Symbol == "USDC" {
			return solana.PublicKeyFromBase58(tok.Address)
		}
	}
	if len(s.chain.Tokens) > 0 {
		return solana.PublicKeyFromBase58(s.chain.Tokens[0].Address)
	}
	return solana.PublicKey{}, fmt.Errorf("no token configured for chain %d", s.chain.ChainID)
}

func getAssociatedTokenAddress(mint, owner solana.PublicKey) (solana.PublicKey, error) {
	addr, _, err := solana.FindAssociatedTokenAddress(owner, mint)
	return addr, err
}

var _ ports.ChainListener = (*SVMListener)(nil)

func isRateLimited(err error) bool {
	var rpcErr *jsonrpc.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == 429
}
