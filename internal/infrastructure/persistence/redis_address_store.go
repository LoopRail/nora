package persistence

import (
	"context"
	"fmt"
	"strings"

	"github.com/redis/go-redis/v9"
)

type RedisAddressRegistry struct {
	redisClient *redis.Client
}

func NewRedisAddressStore(rc *redis.Client) *RedisAddressRegistry {
	return &RedisAddressRegistry{
		redisClient: rc,
	}
}

func (r *RedisAddressRegistry) AddAddress(ctx context.Context, chainID int64, address string) error {
	key := fmt.Sprintf("watched:%d", chainID)
	return r.redisClient.SAdd(ctx, key, strings.ToLower(address)).Err()
}

func (r *RedisAddressRegistry) RemoveAddress(ctx context.Context, chainID int64, address string) error {
	key := fmt.Sprintf("watched:%d", chainID)
	return r.redisClient.SRem(ctx, key, strings.ToLower(address)).Err()
}
func (r *RedisAddressRegistry) HasAddress(ctx context.Context, chainID int64, addr string) (bool, error) {
	key := fmt.Sprintf("watched:%d", chainID)
	return r.redisClient.SIsMember(ctx, key, strings.ToLower(addr)).Result()
}

func (r *RedisAddressRegistry) ListAddresses(ctx context.Context, chainID int64) ([]string, error) {
	key := fmt.Sprintf("watched:%d", chainID)
	return r.redisClient.SMembers(ctx, key).Result()
}
