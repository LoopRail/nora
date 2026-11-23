package persistence

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/redis/go-redis/v9"
)

type RedisBlockStore struct {
	redisClient *redis.Client
}

func NewRedisBlockStore(rc *redis.Client) *RedisBlockStore {
	return &RedisBlockStore{
		redisClient: rc,
	}
}
func (s *RedisBlockStore) SaveLastBlock(ctx context.Context, chainID int64, block uint64) error {
	key := fmt.Sprintf("chain:%d", chainID)

	return s.redisClient.HSet(ctx, key, "last_block", block).Err()
}

func (s *RedisBlockStore) LoadLastBlock(ctx context.Context, chainID int64) (uint64, error) {
	key := fmt.Sprintf("chain:%d", chainID)

	block, err := s.redisClient.HGet(ctx, key, "last_block").Uint64()
	if err == redis.Nil {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}

	return block, nil
}

func (s *RedisBlockStore) SavePending(ctx context.Context, chainID int64, event domain.TransferEvent) error {
	key := fmt.Sprintf("chain:%d:pending", chainID)

	data, err := json.Marshal(event)
	if err != nil {
		return err
	}

	return s.redisClient.HSet(ctx, key, pendingField(event.TxHash, event.LogIndex), data).Err()
}

func (s *RedisBlockStore) LoadPending(ctx context.Context, chainID int64) ([]domain.TransferEvent, error) {
	key := fmt.Sprintf("chain:%d:pending", chainID)

	values, err := s.redisClient.HVals(ctx, key).Result()
	if err != nil {
		return nil, err
	}

	events := make([]domain.TransferEvent, 0, len(values))
	for _, v := range values {
		var event domain.TransferEvent
		if err := json.Unmarshal([]byte(v), &event); err != nil {
			return nil, err
		}
		events = append(events, event)
	}

	return events, nil
}

// DeletePending removes a pending event. The legacy field (tx hash only) is
// removed too so entries written before log-index keying don't linger.
func (s *RedisBlockStore) DeletePending(ctx context.Context, chainID int64, txHash string, logIndex uint) error {
	key := fmt.Sprintf("chain:%d:pending", chainID)

	return s.redisClient.HDel(ctx, key, pendingField(txHash, logIndex), txHash).Err()
}

// pendingField keys a pending event by tx hash and log index so several
// transfers inside one transaction don't overwrite each other.
func pendingField(txHash string, logIndex uint) string {
	return fmt.Sprintf("%s:%d", txHash, logIndex)
}

// Stats returns the number of per-chain block-state hashes and pending sets.
// It uses SCAN rather than KEYS so it never blocks Redis.
func (s *RedisBlockStore) Stats(ctx context.Context) (blocks, pendingSets int64, err error) {
	iter := s.redisClient.Scan(ctx, 0, "chain:*", 100).Iterator()
	for iter.Next(ctx) {
		if strings.HasSuffix(iter.Val(), ":pending") {
			pendingSets++
		} else {
			blocks++
		}
	}
	if err := iter.Err(); err != nil {
		return 0, 0, err
	}
	return blocks, pendingSets, nil
}

func (s *RedisBlockStore) ClearChainState(ctx context.Context, chainID int64) error {
	blockKey := fmt.Sprintf("chain:%d", chainID)
	pendingKey := fmt.Sprintf("chain:%d:pending", chainID)

	if err := s.redisClient.Del(ctx, blockKey).Err(); err != nil {
		return fmt.Errorf("del block key: %w", err)
	}
	if err := s.redisClient.Del(ctx, pendingKey).Err(); err != nil {
		return fmt.Errorf("del pending key: %w", err)
	}
	return nil
}
