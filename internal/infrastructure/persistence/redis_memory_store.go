package persistence

import (
	"context"
	"encoding/json"
	"fmt"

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

	return s.redisClient.HSet(ctx, key, event.TxHash, data).Err()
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

func (s *RedisBlockStore) DeletePending(ctx context.Context, chainID int64, txHash string) error {
	key := fmt.Sprintf("chain:%d:pending", chainID)

	return s.redisClient.HDel(ctx, key, txHash).Err()
}

func (s *RedisBlockStore) Stats(ctx context.Context) (blocks, pendingSets int64, err error) {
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
