package blockchain

import (
	"context"
	"fmt"
	"math/big"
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
	"github.com/LoopRail/nora/internal/infrastructure/config"
	"github.com/LoopRail/nora/pkg/logger"
	"github.com/LoopRail/nora/internal/ports"
)

var transferTopic = crypto.Keccak256Hash([]byte("Transfer(address,address,uint256)"))

const flushInterval = 30 * time.Second

type EVMListener struct {
	chain   config.ChainConfig
	watched ports.AddressRegistry
	pub     ports.Publisher
	store   ports.BlockStore
	status  ports.StatusUpdater

	mu        sync.Mutex
	lastBlock uint64
	dirty     bool
}

func NewEVMListener(chain config.ChainConfig, watched ports.AddressRegistry, pub ports.Publisher, store ports.BlockStore, status ports.StatusUpdater, _ bool) *EVMListener {
	return &EVMListener{
		chain:   chain,
		watched: watched,
		pub:     pub,
		store:   store,
		status:  status,
	}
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

	if err := e.store.SaveLastBlock(ctx, e.chain.ChainID, block); err != nil {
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

	backoff := time.Second
	const maxBackoff = 30 * time.Second

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		logger.Info("evm: connecting ws", "event", "ws_connecting", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "rpc", wsRPC)

		err := e.runWS(ctx, httpClient, wsRPC)
		if ctx.Err() != nil {
			return nil
		}

		logger.Warn("evm: ws disconnected, reconnecting", "event", "ws_disconnect", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "error", err)

		if e.status != nil {
			e.status.SetError(e.chain.ChainID, fmt.Sprintf("ws disconnected: %v", err))
		}

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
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
	sub, err := wsClient.SubscribeFilterLogs(ctx, ethereum.FilterQuery{}, logCh)
	if err != nil {
		logger.Warn("evm: ws subscribe failed, falling back to poll", "event", "ws_poll_fallback", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "error", err)
		return e.runPollLoop(ctx, httpClient)
	}
	defer sub.Unsubscribe()

	logger.Info("evm: ws subscribed", "event", "ws_subscribed", "chain", e.chain.Name, "chain_id", e.chain.ChainID)

	if e.status != nil {
		e.status.SetScanning(e.chain.ChainID, head, e.getLastBlock())
	}

	ticker := time.NewTicker(30 * time.Second)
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
			e.handleLog(ctx, l)
		case <-ticker.C:
			e.gapFillTick(ctx, httpClient)
		case <-flushTicker.C:
			e.flushIfDirty(ctx)
		}
	}
}

func (e *EVMListener) runPollLoop(ctx context.Context, client *ethclient.Client) error {
	logger.Info("evm: poll mode active", "event", "poll_active", "chain", e.chain.Name, "chain_id", e.chain.ChainID)

	ticker := time.NewTicker(consts.EVMPollInterval)
	defer ticker.Stop()

	flushTicker := time.NewTicker(flushInterval)
	defer flushTicker.Stop()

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

	if last >= head {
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
			errStr := err.Error()
			if strings.Contains(errStr, "403") || strings.Contains(errStr, "Archive") {
				logger.Warn("evm: archive limit reached, skipping to head", "event", "archive_skip", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "from", start, "to", to)
				e.setLastBlock(to)
				return nil
			}
			return fmt.Errorf("filter logs %d-%d: %w", start, end, err)
		}

		for _, l := range logs {
			e.handleLog(ctx, l)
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

func (e *EVMListener) handleLog(ctx context.Context, l ethtypes.Log) {
	if len(l.Topics) < 3 || l.Topics[0] != transferTopic {
		return
	}

	from := domain.Address(strings.ToLower(common.HexToAddress(l.Topics[1].Hex()).Hex()))
	to := domain.Address(strings.ToLower(common.HexToAddress(l.Topics[2].Hex()).Hex()))

	isIncoming, _ := e.watched.HasAddress(ctx, e.chain.ChainID, string(to))
	isOutgoing, _ := e.watched.HasAddress(ctx, e.chain.ChainID, string(from))
	if !isIncoming && !isOutgoing {
		return
	}

	direction := domain.Outgoing
	if isIncoming {
		direction = domain.Incoming
	}

	event := domain.TransferEvent{
		TxHash:    l.TxHash.Hex(),
		LogIndex:  l.Index,
		ChainID:   e.chain.ChainID,
		Token:     domain.Address(l.Address.Hex()),
		From:      from,
		To:        to,
		Amount:    new(big.Int).SetBytes(l.Data),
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
}

func (e *EVMListener) tokenAddresses() []common.Address {
	addrs := make([]common.Address, len(e.chain.Tokens))
	for i, tok := range e.chain.Tokens {
		addrs[i] = common.HexToAddress(tok.Address)
	}
	return addrs
}
