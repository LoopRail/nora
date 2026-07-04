package persistence

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/redis/go-redis/v9"
)

type RedisMemoryStore struct {
	redisClient *redis.Client
}

func NewRedisMemoryStore(rc *redis.Client) *RedisMemoryStore {
	return &RedisMemoryStore{
		redisClient: rc,
	}
}
func (s *RedisMemoryStore) SaveLastBlock(ctx context.Context, chainID int64, block uint64) error {
	key := fmt.Sprintf("chain:%d", chainID)

	return s.redisClient.HSet(ctx, key, "last_block", block).Err()
}

func (s *RedisMemoryStore) LoadLastBlock(ctx context.Context, chainID int64) (uint64, error) {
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

func (s *RedisMemoryStore) SavePending(ctx context.Context, chainID int64, event domain.TransferEvent) error {
	key := fmt.Sprintf("chain:%d:pending", chainID)

	data, err := json.Marshal(event)
	if err != nil {
		return err
	}

	return s.redisClient.HSet(ctx, key, event.TxHash, data).Err()
}

func (s *RedisMemoryStore) LoadPending(ctx context.Context, chainID int64) ([]domain.TransferEvent, error) {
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

func (s *RedisMemoryStore) DeletePending(ctx context.Context, chainID int64, txHash string) error {
	key := fmt.Sprintf("chain:%d:pending", chainID)

	return s.redisClient.HDel(ctx, key, txHash).Err()
}

func (s *RedisMemoryStore) Stats(ctx context.Context) (blocks, pendingSets int64, err error) {
	blockKeys, err := s.redisClient.Keys(ctx, "chain:*").Result()
	if err != nil {
		return 0, 0, err
	}

	pendingKeys, err := s.redisClient.Keys(ctx, "chain:*:pending").Result()
	if err != nil {
		return 0, 0, err
	}

	return int64(len(blockKeys)), int64(len(pendingKeys)), nil
}
