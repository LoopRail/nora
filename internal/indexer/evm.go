package indexer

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

	"github.com/LoopRail/nora/internal/config"
	"github.com/LoopRail/nora/internal/consts"
	"github.com/LoopRail/nora/internal/logger"
	noraTypes "github.com/LoopRail/nora/internal/types"
)

var transferTopic = crypto.Keccak256Hash([]byte("Transfer(address,address,uint256)"))

const evmPollInterval = consts.EVMPollInterval

// EVMListener listens for ERC-20 Transfer events on EVM chains.
type EVMListener struct {
	chain   config.ChainConfig
	watched *AddressRegistry
	pub     Publisher

	mu        sync.Mutex
	lastBlock uint64
}

func NewEVMListener(chain config.ChainConfig, watched *AddressRegistry, pub Publisher) *EVMListener {
	return &EVMListener{
		chain:   chain,
		watched: watched,
		pub:     pub,
	}
}

func (e *EVMListener) Start(ctx context.Context) error {
	if err := e.startWS(ctx); err != nil {
		logger.Warn("ws failed, falling back to polling", "chain_id", e.chain.ChainID, "error", err)
		return e.startPoller(ctx)
	}
	return nil
}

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

	logger.Info("ws subscribed", "chain_id", e.chain.ChainID)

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

func (e *EVMListener) startPoller(ctx context.Context) error {
	client, err := ethclient.DialContext(ctx, e.chain.RPC)
	if err != nil {
		return fmt.Errorf("poller dial: %w", err)
	}
	defer client.Close()

	ticker := time.NewTicker(evmPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := e.poll(ctx, client); err != nil {
				logger.Error("poll error", "chain_id", e.chain.ChainID, "error", err)
			}
		}
	}
}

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
	}
	if fromBlock >= head {
		return nil
	}

	logs, err := client.FilterLogs(ctx, ethereum.FilterQuery{
		FromBlock: new(big.Int).SetUint64(fromBlock),
		ToBlock:   new(big.Int).SetUint64(head),
		Addresses: e.tokenAddresses(),
		Topics:    [][]common.Hash{{transferTopic}},
	})
	if err != nil {
		return fmt.Errorf("filter logs: %w", err)
	}

	for _, l := range logs {
		e.handleLog(ctx, l)
	}

	e.mu.Lock()
	e.lastBlock = head
	e.mu.Unlock()

	return nil
}

func (e *EVMListener) handleLog(ctx context.Context, l ethtypes.Log) {
	if len(l.Topics) < 3 {
		return
	}

	from := noraTypes.Address(common.HexToAddress(l.Topics[1].Hex()).Hex())
	to := noraTypes.Address(common.HexToAddress(l.Topics[2].Hex()).Hex())

	isIncoming := e.watched.Has(to)
	isOutgoing := e.watched.Has(from)
	if !isIncoming && !isOutgoing {
		return
	}

	direction := Outgoing
	if isIncoming {
		direction = Incoming
	}

	event := TransferEvent{
		TxHash:    l.TxHash.Hex(),
		ChainID:   e.chain.ChainID,
		From:      from,
		To:        to,
		Amount:    new(big.Int).SetBytes(l.Data),
		BlockNum:  l.BlockNumber,
		Direction: direction,
		Status:    Pending,
		Timestamp: time.Now(),
	}

	if err := e.pub.Publish(ctx, event); err != nil {
		logger.Error("publish failed", "chain_id", e.chain.ChainID, "error", err)
	}
}

func (e *EVMListener) tokenAddresses() []common.Address {
	addrs := make([]common.Address, len(e.chain.Tokens))
	for i, tok := range e.chain.Tokens {
		addrs[i] = common.HexToAddress(tok.Address)
	}
	return addrs
}
