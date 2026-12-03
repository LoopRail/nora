package blockchain

import (
	"context"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"

	"github.com/LoopRail/nora/internal/consts"
	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/logger"
)

var transferTopic = crypto.Keccak256Hash([]byte("Transfer(address,address,uint256)"))

const flushInterval = 30 * time.Second

// wsHealthyAfter is how long a WS connection must last to reset the reconnect backoff.
// wsInitialBackoff is the first reconnect delay; both are variables so tests can shrink them.
var (
	wsHealthyAfter   = time.Minute
	wsInitialBackoff = time.Second
)

type EVMListener struct {
	chain   domain.Chain
	watched ports.AddressRegistry
	pub     ports.Publisher
	store   ports.BlockStore
	status  ports.StatusUpdater

	// Zero means the default; set through Deps.Timing.
	pollInterval    time.Duration
	gapFillInterval time.Duration

	mu        sync.Mutex
	lastBlock uint64
	dirty     bool
	seen      map[string]struct{} // logs already handled in this process, see claim
}

// maxSeenLogs bounds the in-memory set of handled logs.
const maxSeenLogs = 20000

func NewEVMListener(chain domain.Chain, watched ports.AddressRegistry, pub ports.Publisher, store ports.BlockStore, status ports.StatusUpdater) *EVMListener {
	return &EVMListener{
		chain:   chain,
		watched: watched,
		pub:     pub,
		store:   store,
		status:  status,
		seen:    make(map[string]struct{}),
	}
}

// claim reports whether this log is new, and marks it handled. The live
// subscription and the periodic gap-fill scan can both read the same log; without
// this it would be published twice. The block hash is part of the key so that
// after a re-org the same transaction mined into a different block still counts.
// The set is a bounded cache: across restarts delivery stays at-least-once.
func (e *EVMListener) claim(l ethtypes.Log) bool {
	key := l.TxHash.Hex() + ":" + strconv.FormatUint(uint64(l.Index), 10) + ":" + l.BlockHash.Hex()
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, dup := e.seen[key]; dup {
		return false
	}
	if len(e.seen) >= maxSeenLogs {
		e.seen = make(map[string]struct{}, maxSeenLogs)
	}
	e.seen[key] = struct{}{}
	return true
}

func (e *EVMListener) setLastBlock(block uint64) {
	e.mu.Lock()
	e.lastBlock = block
	e.dirty = true
	e.mu.Unlock()
}

func (e *EVMListener) getLastBlock() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lastBlock
}

func (e *EVMListener) flushIfDirty(ctx context.Context) {
	e.mu.Lock()
	if !e.dirty {
		e.mu.Unlock()
		return
	}
	block := e.lastBlock
	e.dirty = false
	e.mu.Unlock()

	// ctx is usually already cancelled on the shutdown flush, so detach it.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := e.store.SaveLastBlock(saveCtx, e.chain.ChainID, block); err != nil {
		e.mu.Lock()
		e.dirty = true
		e.mu.Unlock()
		logger.Warn("evm: flush block failed", "chain_id", e.chain.ChainID, "error", err)
	}
}

func (e *EVMListener) Start(ctx context.Context) error {
	// Load last block from Redis once at startup
	lb, err := e.store.LoadLastBlock(ctx, e.chain.ChainID)
	if err != nil {
		logger.Warn("evm: failed to load last block", "chain", e.chain.Name, "error", err)
	}
	if lb > 0 {
		e.setLastBlock(lb)
		logger.Info("evm: loaded last block from redis", "chain", e.chain.Name, "block", lb)
	}

	return e.startWSWithReconnect(ctx)
}

func (e *EVMListener) startWSWithReconnect(ctx context.Context) error {
	httpClient, err := ethclient.DialContext(ctx, e.chain.RPC.HTTP)
	if err != nil {
		return fmt.Errorf("http dial: %w", err)
	}
	defer httpClient.Close()

	wsRPC := e.chain.RPC.WSS
	if wsRPC == "" {
		logger.Info("evm: no wss configured, using poll mode", "event", "poll_mode", "chain", e.chain.Name)
		return e.runPollLoop(ctx, httpClient)
	}

	backoff := wsInitialBackoff
	const maxBackoff = 30 * time.Second

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		logger.Info("evm: connecting ws", "event", "ws_connecting", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "rpc", domain.RedactURL(wsRPC))

		started := time.Now()
		err := e.runWS(ctx, httpClient, wsRPC)
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(started) > wsHealthyAfter {
			backoff = wsInitialBackoff
		}

		reason := scrub(err.Error(), e.chain) // dial errors can echo the URL, and with it an API key
		logger.Warn("evm: ws disconnected, reconnecting", "event", "ws_disconnect", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "error", reason)

		if e.status != nil {
			e.status.SetError(e.chain.ChainID, "ws disconnected: "+reason)
		}

		// A dead WebSocket must cost latency, not correctness: keep indexing over HTTP
		// while waiting to reconnect. (Some public RPCs, e.g. Base and Arbitrum, never
		// served WebSockets at all.)
		if !e.pollWhileWaiting(ctx, httpClient, backoff) {
			return nil
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

// pollWhileWaiting keeps the indexer scanning over HTTP for d (the reconnect
// backoff). It reports false if ctx ended first.
func (e *EVMListener) pollWhileWaiting(ctx context.Context, client *ethclient.Client, d time.Duration) bool {
	wait := time.NewTimer(d)
	defer wait.Stop()
	tick := time.NewTicker(orDefault(e.pollInterval, consts.EVMPollInterval))
	defer tick.Stop()

	scan := func() {
		e.gapFillTick(ctx, client)
		e.flushIfDirty(ctx)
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

func (e *EVMListener) runWS(ctx context.Context, httpClient *ethclient.Client, wsRPC string) error {
	wsClient, err := ethclient.DialContext(ctx, wsRPC)
	if err != nil {
		return fmt.Errorf("ws dial: %w", err)
	}
	defer wsClient.Close()

	head, err := httpClient.BlockNumber(ctx)
	if err != nil {
		return fmt.Errorf("head block: %w", err)
	}

	lastBlock := e.getLastBlock()

	if lastBlock == 0 {
		e.setLastBlock(head)
		_ = e.store.SaveLastBlock(ctx, e.chain.ChainID, head)
		logger.Info("evm: initialized", "event", "poll_init", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "block", head)
		lastBlock = head
	}

	if lastBlock < head {
		logger.Info("evm: catching up", "event", "catchup", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "from", lastBlock, "to", head)
		if err := e.fillGap(ctx, httpClient, lastBlock+1, head); err != nil {
			return fmt.Errorf("gap fill: %w", err)
		}
	}

	logCh := make(chan ethtypes.Log, 100)
	sub, err := wsClient.SubscribeFilterLogs(ctx, ethereum.FilterQuery{
		Addresses: e.tokenAddresses(),
		Topics:    [][]common.Hash{{transferTopic}},
	}, logCh)
	if err != nil {
		logger.Warn("evm: ws subscribe failed, falling back to poll", "event", "ws_poll_fallback", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "error", err)
		return e.runPollLoop(ctx, httpClient)
	}
	defer sub.Unsubscribe()

	logger.Info("evm: ws subscribed", "event", "ws_subscribed", "chain", e.chain.Name, "chain_id", e.chain.ChainID)

	if e.status != nil {
		e.status.SetScanning(e.chain.ChainID, head, e.getLastBlock())
	}

	ticker := time.NewTicker(orDefault(e.gapFillInterval, 30*time.Second))
	defer ticker.Stop()

	flushTicker := time.NewTicker(flushInterval)
	defer flushTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			e.flushIfDirty(ctx)
			return nil
		case err := <-sub.Err():
			e.flushIfDirty(ctx)
			return fmt.Errorf("ws error: %w", err)
		case l := <-logCh:
			if err := e.handleLog(ctx, l); err != nil {
				// Rewind so the reconnect's gap fill re-evaluates this log
				// instead of a later log advancing the cursor past it.
				if l.BlockNumber > 0 && e.getLastBlock() >= l.BlockNumber {
					e.setLastBlock(l.BlockNumber - 1)
				}
				e.flushIfDirty(ctx)
				return fmt.Errorf("handle log: %w", err)
			}
		case <-ticker.C:
			e.gapFillTick(ctx, httpClient)
		case <-flushTicker.C:
			e.flushIfDirty(ctx)
		}
	}
}

func (e *EVMListener) runPollLoop(ctx context.Context, client *ethclient.Client) error {
	logger.Info("evm: poll mode active", "event", "poll_active", "chain", e.chain.Name, "chain_id", e.chain.ChainID)

	ticker := time.NewTicker(orDefault(e.pollInterval, consts.EVMPollInterval))
	defer ticker.Stop()

	flushTicker := time.NewTicker(flushInterval)
	defer flushTicker.Stop()

	// Scan once right away rather than waiting a full poll interval.
	e.gapFillTick(ctx, client)

	for {
		select {
		case <-ctx.Done():
			e.flushIfDirty(ctx)
			return nil
		case <-ticker.C:
			e.gapFillTick(ctx, client)
		case <-flushTicker.C:
			e.flushIfDirty(ctx)
		}
	}
}

func (e *EVMListener) gapFillTick(ctx context.Context, client *ethclient.Client) {
	head, err := client.BlockNumber(ctx)
	if err != nil {
		logger.Warn("evm: head block failed", "chain", e.chain.Name, "error", err)
		return
	}

	last := e.getLastBlock()

	// A fresh listener starts at the chain head rather than backfilling the
	// whole history from block 1.
	if last == 0 {
		e.setLastBlock(head)
		e.flushIfDirty(ctx)
		logger.Info("evm: initialized", "event", "poll_init", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "block", head)
		if e.status != nil {
			e.status.SetScanning(e.chain.ChainID, head, head)
		}
		return
	}

	if last >= head {
		// Nothing to scan, but the dashboard must still see the current head: live
		// logs advance the cursor, so without this the status freezes at its start-up values.
		if e.status != nil {
			e.status.SetScanning(e.chain.ChainID, head, last)
		}
		return
	}

	logger.Debug("evm: gap fill tick", "event", "gap_fill", "chain", e.chain.Name, "from", last+1, "to", head)
	if err := e.fillGap(ctx, client, last+1, head); err != nil {
		logger.Warn("evm: gap fill failed", "chain", e.chain.Name, "error", err)
	}
}

const evmMaxBlockRange uint64 = 2000

func (e *EVMListener) fillGap(ctx context.Context, client *ethclient.Client, from, to uint64) error {
	for start := from; start <= to; start += evmMaxBlockRange + 1 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		end := start + evmMaxBlockRange
		if end > to {
			end = to
		}

		logs, err := client.FilterLogs(ctx, ethereum.FilterQuery{
			FromBlock: new(big.Int).SetUint64(start),
			ToBlock:   new(big.Int).SetUint64(end),
			Addresses: e.tokenAddresses(),
			Topics:    [][]common.Hash{{transferTopic}},
		})
		if err != nil {
			if isArchiveLimitError(err) {
				logger.Warn("evm: archive limit reached, skipping to head", "event", "archive_skip", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "from", start, "to", to)
				e.setLastBlock(to)
				return nil
			}
			return fmt.Errorf("filter logs %d-%d: %w", start, end, err)
		}

		for _, l := range logs {
			if err := e.handleLog(ctx, l); err != nil {
				return fmt.Errorf("handle log in %d-%d: %w", start, end, err)
			}
		}

		e.setLastBlock(end)
	}

	if e.status != nil {
		if head, err := client.BlockNumber(ctx); err == nil {
			e.status.SetScanning(e.chain.ChainID, head, e.getLastBlock())
		}
	}

	return nil
}

// handleLog processes one Transfer log. It returns an error only when the
// watched-address lookup fails, so callers can avoid advancing the block
// cursor past a log that was never evaluated.
func (e *EVMListener) handleLog(ctx context.Context, l ethtypes.Log) error {
	if l.Removed || len(l.Topics) < 3 || l.Topics[0] != transferTopic {
		return nil
	}
	tok, ok := e.tokenForEmitter(l.Address)
	if !ok {
		return nil
	}

	from := domain.Address(strings.ToLower(common.HexToAddress(l.Topics[1].Hex()).Hex()))
	to := domain.Address(strings.ToLower(common.HexToAddress(l.Topics[2].Hex()).Hex()))

	isIncoming, err := e.watched.HasAddress(ctx, e.chain.ChainID, string(to))
	if err != nil {
		logger.Error("evm: address lookup failed", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "tx", l.TxHash.Hex(), "error", err)
		return err
	}
	isOutgoing, err := e.watched.HasAddress(ctx, e.chain.ChainID, string(from))
	if err != nil {
		logger.Error("evm: address lookup failed", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "tx", l.TxHash.Hex(), "error", err)
		return err
	}
	if !isIncoming && !isOutgoing {
		return nil
	}

	// Amounts are in the emitter's precision (Arc logs at 18 decimals while the
	// token has 6); zero-value transfers are noise and a common poisoning trick.
	amount := tok.ScaleEventAmount(new(big.Int).SetBytes(l.Data))
	if amount.Sign() == 0 {
		return nil
	}

	if !e.claim(l) {
		return nil // already handled by the other path (live subscription vs gap fill)
	}

	direction := domain.Outgoing
	if isIncoming {
		direction = domain.Incoming
	}

	event := domain.TransferEvent{
		TxHash:    l.TxHash.Hex(),
		LogIndex:  l.Index,
		ChainID:   e.chain.ChainID,
		Token:     domain.Address(common.HexToAddress(tok.Address).Hex()),
		From:      from,
		To:        to,
		Amount:    amount,
		BlockNum:  l.BlockNumber,
		BlockHash: l.BlockHash.Hex(),
		Direction: direction,
		Status:    domain.Pending,
		Timestamp: time.Now(),
	}

	logger.Info("transfer detected",
		"event", "transfer_detected",
		"chain", e.chain.Name, "chain_id", e.chain.ChainID, "network_type", "evm",
		"direction", string(direction), "tx", event.TxHash, "block", event.BlockNum,
		"from", string(from), "to", string(to), "amount", event.Amount.String(),
	)

	if err := e.store.SavePending(ctx, e.chain.ChainID, event); err != nil {
		logger.Error("save pending failed", "event", "save_error", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "tx", event.TxHash, "error", err)
	}

	if err := e.pub.Publish(ctx, event); err != nil {
		logger.Error("publish failed", "event", "publish_error", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "tx", event.TxHash, "error", err)
	}

	if l.BlockNumber > e.getLastBlock() {
		e.setLastBlock(l.BlockNumber)
	}
	return nil
}

// tokenForEmitter finds the configured token whose transfers are logged by addr.
func (e *EVMListener) tokenForEmitter(addr common.Address) (domain.Token, bool) {
	for _, tok := range e.chain.Tokens {
		if common.HexToAddress(tok.EmitterAddress()) == addr {
			return tok, true
		}
	}
	return domain.Token{}, false
}

// tokenAddresses returns the contracts to query logs from (deduplicated).
func (e *EVMListener) tokenAddresses() []common.Address {
	seen := make(map[common.Address]struct{}, len(e.chain.Tokens))
	addrs := make([]common.Address, 0, len(e.chain.Tokens))
	for _, tok := range e.chain.Tokens {
		a := common.HexToAddress(tok.EmitterAddress())
		if _, dup := seen[a]; dup {
			continue
		}
		seen[a] = struct{}{}
		addrs = append(addrs, a)
	}
	return addrs
}

// isArchiveLimitError reports whether an RPC error means the node refuses to
// serve logs this far back (typical of non-archive or free-tier endpoints).
func isArchiveLimitError(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "archive") || strings.Contains(msg, "403 forbidden")
}
