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

// normalizeAddress lowercases EVM (0x-prefixed) addresses so lookups are
// case-insensitive. Other formats (e.g. Solana base58) are case-sensitive and
// must be stored verbatim.
func normalizeAddress(addr string) string {
	if strings.HasPrefix(addr, "0x") || strings.HasPrefix(addr, "0X") {
		return strings.ToLower(addr)
	}
	return addr
}

func (r *RedisAddressRegistry) AddAddress(ctx context.Context, chainID int64, address string) error {
	key := fmt.Sprintf("watched:%d", chainID)
	return r.redisClient.SAdd(ctx, key, normalizeAddress(address)).Err()
}

func (r *RedisAddressRegistry) RemoveAddress(ctx context.Context, chainID int64, address string) error {
	key := fmt.Sprintf("watched:%d", chainID)
	return r.redisClient.SRem(ctx, key, normalizeAddress(address)).Err()
}

func (r *RedisAddressRegistry) HasAddress(ctx context.Context, chainID int64, addr string) (bool, error) {
	key := fmt.Sprintf("watched:%d", chainID)
	return r.redisClient.SIsMember(ctx, key, normalizeAddress(addr)).Result()
}

func (r *RedisAddressRegistry) ListAddresses(ctx context.Context, chainID int64) ([]string, error) {
	key := fmt.Sprintf("watched:%d", chainID)
	return r.redisClient.SMembers(ctx, key).Result()
}
