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

const evmPollInterval = consts.EVMPollInterval

// EVMListener listens for ERC-20 Transfer events on EVM chains.
type EVMListener struct {
	chain   config.ChainConfig
	watched ports.AddressRegistry
	pub     ports.Publisher
	store   ports.BlockStore
	status  ports.StatusUpdater

	mu        sync.Mutex
	lastBlock uint64
}

func NewEVMListener(chain config.ChainConfig, watched ports.AddressRegistry, pub ports.Publisher, store ports.BlockStore, status ports.StatusUpdater) *EVMListener {
	return &EVMListener{
		chain:   chain,
		watched: watched,
		pub:     pub,
		store:   store,
		status:  status,
	}
}

func (e *EVMListener) Start(ctx context.Context) error {
	// resume from persisted block if available
	lb, err := e.store.LoadLastBlock(ctx, e.chain.ChainID)
	if err != nil {
		logger.Warn("failed to load last block", "event", "block_load_error", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "network_type", "evm", "error", err)
	} else if lb > 0 {
		e.lastBlock = lb
		logger.Info("resuming from block", "event", "poll_resume", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "network_type", "evm", "block", lb)
	}

	if err := e.startWS(ctx); err != nil {
		logger.Warn("ws failed, falling back to polling", "event", "ws_fallback", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "network_type", "evm", "error", err)
		return e.startPoller(ctx)
	}
	return nil
}

// ---------------------------------------------------------------------------
// WebSocket subscription
// ---------------------------------------------------------------------------

func (e *EVMListener) startWS(ctx context.Context) error {
	wsRPC := strings.Replace(e.chain.RPC, "https://", "wss://", 1)

	client, err := ethclient.DialContext(ctx, wsRPC)
	if err != nil {
		return fmt.Errorf("ws dial: %w", err)
	}
	defer client.Close()

	query := ethereum.FilterQuery{
		Addresses: e.tokenAddresses(),
		Topics:    [][]common.Hash{{transferTopic}},
	}

	logCh := make(chan ethtypes.Log, 100)
	sub, err := client.SubscribeFilterLogs(ctx, query, logCh)
	if err != nil {
		return fmt.Errorf("ws subscribe: %w", err)
	}
	defer sub.Unsubscribe()

	logger.Info("ws subscribed", "event", "ws_subscribed", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "network_type", "evm")

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-sub.Err():
			return fmt.Errorf("ws dropped: %w", err)
		case l := <-logCh:
			e.handleLog(ctx, l)
		}
	}
}

// ---------------------------------------------------------------------------
// Polling fallback with retry
// ---------------------------------------------------------------------------

func (e *EVMListener) startPoller(ctx context.Context) error {
	client, err := ethclient.DialContext(ctx, e.chain.RPC)
	if err != nil {
		return fmt.Errorf("poller dial: %w", err)
	}
	defer client.Close()

	// Report head block immediately so the dashboard shows chain state
	if head, err := client.BlockNumber(ctx); err == nil && e.status != nil {
		e.status.SetScanning(e.chain.ChainID, head, e.lastBlock)
	}

	ticker := time.NewTicker(evmPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := e.pollWithRetry(ctx, client); err != nil {
				logger.Error("poll failed after retries", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "network_type", "evm", "error", err)
				if e.status != nil {
					e.status.SetError(e.chain.ChainID, err.Error())
				}
			}
		}
	}
}

func (e *EVMListener) pollWithRetry(ctx context.Context, client *ethclient.Client) error {
	const maxRetries = 5
	backoff := 500 * time.Millisecond

	var lastErr error
	for i := 0; i < maxRetries; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff):
				backoff *= 2
				if backoff > 30*time.Second {
					backoff = 30 * time.Second
				}
			}
		}
		if err := e.poll(ctx, client); err != nil {
			lastErr = err
			logger.Warn("poll attempt failed", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "network_type", "evm", "attempt", i+1, "error", err)
			continue
		}
		return nil
	}
	return fmt.Errorf("poll exhausted %d retries: %w", maxRetries, lastErr)
}

const evmMaxBlockRange uint64 = 2000

func (e *EVMListener) poll(ctx context.Context, client *ethclient.Client) error {
	e.mu.Lock()
	fromBlock := e.lastBlock
	e.mu.Unlock()

	head, err := client.BlockNumber(ctx)
	if err != nil {
		return fmt.Errorf("block number: %w", err)
	}
	if fromBlock == 0 {
		fromBlock = head
		e.mu.Lock()
		e.lastBlock = head
		e.mu.Unlock()
		logger.Info("evm poll: initialized", "event", "poll_init", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "network_type", "evm", "block", head)
		if err := e.store.SaveLastBlock(ctx, e.chain.ChainID, head); err != nil {
			logger.Warn("evm poll: save block failed", "event", "poll_error", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "error", err)
		}
		if e.status != nil {
			e.status.SetScanning(e.chain.ChainID, head, head)
		}
		return nil
	}
	if fromBlock >= head {
		logger.Debug("evm poll: no new blocks", "event", "poll_no_new_blocks", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "head", head)
		if e.status != nil {
			e.status.SetScanning(e.chain.ChainID, head, fromBlock)
		}
		return nil
	}

	totalBlocks := head - fromBlock
	logger.Info("evm poll: scanning", "event", "poll_scan", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "from", fromBlock, "to", head, "blocks", totalBlocks)

	for start := fromBlock; start <= head; start += evmMaxBlockRange + 1 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		end := start + evmMaxBlockRange
		if end > head {
			end = head
		}

		logs, err := client.FilterLogs(ctx, ethereum.FilterQuery{
			FromBlock: new(big.Int).SetUint64(start),
			ToBlock:   new(big.Int).SetUint64(end),
			Addresses: e.tokenAddresses(),
			Topics:    [][]common.Hash{{transferTopic}},
		})
		if err != nil {
			return fmt.Errorf("filter logs %d-%d: %w", start, end, err)
		}

		if len(logs) > 0 {
			logger.Info("evm poll: found transfers", "event", "transfers_found", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "count", len(logs), "from", start, "to", end)
		}

		for _, l := range logs {
			e.handleLog(ctx, l)
		}
	}

	e.mu.Lock()
	e.lastBlock = head
	e.mu.Unlock()

	if err := e.store.SaveLastBlock(ctx, e.chain.ChainID, head); err != nil {
		logger.Warn("evm poll: save block failed", "event", "poll_error", "chain", e.chain.Name, "chain_id", e.chain.ChainID, "error", err)
	}

	if e.status != nil {
		e.status.SetScanning(e.chain.ChainID, head, head)
	}

	return nil
}

// ---------------------------------------------------------------------------
// Log handling
// ---------------------------------------------------------------------------

func (e *EVMListener) handleLog(ctx context.Context, l ethtypes.Log) {
	if len(l.Topics) < 3 {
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
}

func (e *EVMListener) tokenAddresses() []common.Address {
	addrs := make([]common.Address, len(e.chain.Tokens))
	for i, tok := range e.chain.Tokens {
		addrs[i] = common.HexToAddress(tok.Address)
	}
	return addrs
}
