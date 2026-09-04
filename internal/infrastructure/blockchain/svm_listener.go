package blockchain

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"
	"sync"
	"time"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"
	"github.com/gagliardetto/solana-go/rpc/jsonrpc"

	"github.com/LoopRail/nora/internal/consts"
	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/config"
	"github.com/LoopRail/nora/pkg/logger"
	"github.com/LoopRail/nora/internal/ports"
)

const svmPollInterval = consts.SVMPollInterval

var confirmationStatusFinalized = rpc.ConfirmationStatusType("finalized")

type SVMListener struct {
	chain   config.ChainConfig
	watched ports.AddressRegistry
	pub     ports.Publisher
	store   ports.BlockStore
	status  ports.StatusUpdater

	mu        sync.Mutex
	lastSlot  uint64
	dirty     bool
	seenSigs  map[string]struct{}
}

func NewSVMListener(chain config.ChainConfig, watched ports.AddressRegistry, pub ports.Publisher, store ports.BlockStore, status ports.StatusUpdater, _ bool) *SVMListener {
	return &SVMListener{
		chain:    chain,
		watched:  watched,
		pub:      pub,
		store:    store,
		status:   status,
		seenSigs: make(map[string]struct{}),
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

func (s *SVMListener) flushIfDirty(ctx context.Context) {
	s.mu.Lock()
	if !s.dirty {
		s.mu.Unlock()
		return
	}
	slot := s.lastSlot
	s.dirty = false
	s.mu.Unlock()

	if err := s.store.SaveLastBlock(ctx, s.chain.ChainID, slot); err != nil {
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

	client := rpc.New(s.chain.RPC.HTTP)

	idleInterval := 30 * time.Second
	activeInterval := svmPollInterval
	interval := idleInterval
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	flushTicker := time.NewTicker(flushInterval)
	defer flushTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			s.flushIfDirty(ctx)
			return nil
		case <-ticker.C:
			hasAddrs, err := s.poll(ctx, client)
			if err != nil {
				logger.Error("svm poll failed", "event", "poll_error", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "error", err)
				if s.status != nil {
					s.status.SetError(s.chain.ChainID, err.Error())
				}
			}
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

func (s *SVMListener) poll(ctx context.Context, client *rpc.Client) (bool, error) {
	mint, err := s.usdcMint()
	if err != nil {
		return false, fmt.Errorf("usdc mint: %w", err)
	}

	// Get the actual current slot from the chain, not from signatures
	slot, err := client.GetSlot(ctx, rpc.CommitmentConfirmed)
	if err != nil {
		return false, fmt.Errorf("get slot: %w", err)
	}
	headSlot := slot

	limit := 50
	allSigs, err := client.GetSignaturesForAddressWithOpts(ctx, mint, &rpc.GetSignaturesForAddressOpts{
		Commitment: rpc.CommitmentConfirmed,
		Limit:      &limit,
	})
	if err != nil {
		return false, fmt.Errorf("get mint signatures: %w", err)
	}

	logger.Info("svm poll: found transfers on-chain", "event", "transfers_found", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "count", len(allSigs), "mint", mint.String(), "head_slot", headSlot)

	lastSlot := s.getLastSlot()

	if lastSlot == 0 && headSlot > 0 {
		s.setLastSlot(headSlot)
		_ = s.store.SaveLastBlock(ctx, s.chain.ChainID, headSlot)
		logger.Info("svm: initialized", "event", "slot_init", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "slot", headSlot)
		lastSlot = headSlot
	}

	addrs, err := s.watched.ListAddresses(ctx, s.chain.ChainID)
	if err != nil {
		return false, fmt.Errorf("list addresses: %w", err)
	}
	if len(addrs) == 0 {
		if s.status != nil {
			s.status.SetScanning(s.chain.ChainID, headSlot, lastSlot)
		}
		return false, nil
	}

	logger.Info("svm poll: scanning watched addresses", "event", "poll_scan", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "addresses", len(addrs), "last_slot", lastSlot)

	var totalSigs int
	var totalDetected int

	for _, addrStr := range addrs {
		owner, err := solana.PublicKeyFromBase58(addrStr)
		if err != nil {
			logger.Warn("invalid watched address", "event", "invalid_address", "chain", s.chain.Name, "addr", addrStr, "error", err)
			continue
		}

		ata := getAssociatedTokenAddress(mint, owner)

		sigs, detected, err := s.pollATA(ctx, client, ata, owner)
		if err != nil {
			logger.Warn("poll ATA failed", "event", "ata_poll_error", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "ata", ata.String(), "error", err)
			continue
		}
		totalSigs += sigs
		totalDetected += detected
	}

	lastSlot = s.getLastSlot()

	logger.Info("svm poll: summary", "event", "poll_summary", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "signatures", totalSigs, "detected", totalDetected)

	// Always persist the latest slot
	if headSlot > lastSlot {
		s.setLastSlot(headSlot)
		lastSlot = headSlot
	}

	if s.status != nil {
		s.status.SetScanning(s.chain.ChainID, headSlot, lastSlot)
	}

	return true, nil
}

func (s *SVMListener) pollATA(ctx context.Context, client *rpc.Client, ata solana.PublicKey, owner solana.PublicKey) (int, int, error) {
	limit := 20

	sigs, err := client.GetSignaturesForAddressWithOpts(ctx, ata, &rpc.GetSignaturesForAddressOpts{
		Commitment: rpc.CommitmentConfirmed,
		Limit:      &limit,
	})
	if err != nil {
		return 0, 0, fmt.Errorf("get signatures: %w", err)
	}

	lastSlot := s.getLastSlot()

	var detected int
	var newestSlot uint64
	for i := len(sigs) - 1; i >= 0; i-- {
		sig := sigs[i]

		sigStr := sig.Signature.String()

		s.mu.Lock()
		if _, ok := s.seenSigs[sigStr]; ok {
			s.mu.Unlock()
			continue
		}
		s.seenSigs[sigStr] = struct{}{}
		s.mu.Unlock()

		if sig.Slot <= lastSlot {
			continue
		}

		// Throttle RPC calls to avoid rate limits
		time.Sleep(100 * time.Millisecond)

		event, err := s.fetchAndParse(ctx, client, sig, owner)
		if err != nil {
			logger.Warn("fetch tx failed", "event", "fetch_tx_error", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "sig", sigStr, "error", err)
			continue
		}
		if event == nil {
			continue
		}

		detected++

		logger.Info("transfer detected",
			"event", "transfer_detected",
			"chain", s.chain.Name, "chain_id", s.chain.ChainID, "network_type", "svm",
			"direction", string(event.Direction), "tx", event.TxHash, "slot", event.BlockNum,
			"from", string(event.From), "to", string(event.To), "amount", event.Amount.String(),
		)

		if err := s.store.SavePending(ctx, s.chain.ChainID, *event); err != nil {
			logger.Error("save pending failed", "event", "save_error", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "tx", event.TxHash, "error", err)
		}

		if err := s.pub.Publish(ctx, *event); err != nil {
			logger.Error("publish failed", "event", "publish_error", "chain", s.chain.Name, "chain_id", s.chain.ChainID, "tx", event.TxHash, "error", err)
		}

		if sig.Slot > newestSlot {
			newestSlot = sig.Slot
		}
	}

	if newestSlot > lastSlot {
		s.setLastSlot(newestSlot)
	}

	return len(sigs), detected, nil
}

func (s *SVMListener) fetchAndParse(ctx context.Context, client *rpc.Client, sig *rpc.TransactionSignature, owner solana.PublicKey) (*domain.TransferEvent, error) {
	maxVer := uint64(0)

	var parsed *rpc.GetParsedTransactionResult
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(500*(1<<uint(attempt-1))) * time.Millisecond)
		}
		parsed, err = client.GetParsedTransaction(ctx, sig.Signature, &rpc.GetParsedTransactionOpts{
			Commitment:                     rpc.CommitmentConfirmed,
			MaxSupportedTransactionVersion: &maxVer,
		})
		if err == nil {
			break
		}
		if !isRateLimited(err) {
			return nil, fmt.Errorf("get parsed tx: %w", err)
		}
		logger.Warn("rpc rate limited, retrying", "event", "rpc_rate_limit", "chain", s.chain.Name, "attempt", attempt+1)
	}
	if err != nil {
		return nil, fmt.Errorf("get parsed tx after retries: %w", err)
	}
	if parsed == nil || parsed.Transaction == nil || parsed.Meta == nil {
		return nil, nil
	}
	if parsed.Meta.Err != nil {
		return nil, nil
	}

	mint, _ := s.usdcMint()

	for _, inst := range parsed.Transaction.Message.Instructions {
		if inst.ProgramId != solana.TokenProgramID {
			continue
		}
		if inst.Parsed == nil {
			continue
		}

		parsedJSON, err := json.Marshal(inst.Parsed)
		if err != nil {
			continue
		}

		var ixInfo struct {
			Info map[string]any `json:"info"`
			Type string         `json:"type"`
		}
		if err := json.Unmarshal(parsedJSON, &ixInfo); err != nil {
			continue
		}

		ixType := ixInfo.Type
		info := ixInfo.Info

		if ixType != "transfer" && ixType != "transferChecked" {
			continue
		}

		sourceStr, _ := info["source"].(string)
		destStr, _ := info["destination"].(string)
		if sourceStr == "" || destStr == "" {
			sourceStr, _ = info["from"].(string)
			destStr, _ = info["to"].(string)
		}

		source, err := solana.PublicKeyFromBase58(sourceStr)
		if err != nil {
			continue
		}
		dest, err := solana.PublicKeyFromBase58(destStr)
		if err != nil {
			continue
		}

		if ixType == "transferChecked" {
			tokenMintStr, _ := info["mint"].(string)
			if tokenMintStr != "" && mint.String() != tokenMintStr {
				continue
			}
		}

		if source != owner && dest != owner {
			continue
		}

		amount := parseTokenAmount(info)
		if amount == 0 {
			continue
		}

		direction := domain.Outgoing
		if dest == owner {
			direction = domain.Incoming
		}

		status := domain.Pending
		if sig.ConfirmationStatus == confirmationStatusFinalized {
			status = domain.Confirmed
		}

		event := domain.TransferEvent{
			TxHash:    sig.Signature.String(),
			LogIndex:  0,
			ChainID:   s.chain.ChainID,
			Token:     domain.Address(mint.String()),
			From:      domain.Address(source.String()),
			To:        domain.Address(dest.String()),
			Amount:    new(big.Int).SetUint64(amount),
			BlockNum:  sig.Slot,
			BlockHash: "",
			Direction: direction,
			Status:    status,
			Timestamp: time.Now(),
		}

		return &event, nil
	}

	return nil, nil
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

func getAssociatedTokenAddress(mint, owner solana.PublicKey) solana.PublicKey {
	seeds := [][]byte{
		owner.Bytes(),
		solana.TokenProgramID.Bytes(),
		mint.Bytes(),
	}
	addr, _ := solana.CreateProgramAddress(seeds, solana.SPLAssociatedTokenAccountProgramID)
	return addr
}

var _ ports.ChainListener = (*SVMListener)(nil)

func isRateLimited(err error) bool {
	if rpcErr, ok := err.(*jsonrpc.RPCError); ok {
		return rpcErr.Code == 429
	}
	return false
}
