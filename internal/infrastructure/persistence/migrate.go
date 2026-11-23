package persistence

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/redis/go-redis/v9"
)

// MigrateChainID moves all persisted state of a chain from one id to another:
// the watched-address set, the block cursor and the pending events (whose
// embedded chain_id is rewritten too).
//
// It is idempotent and safe to re-run after a crash: keys already moved are
// skipped. It refuses to overwrite existing data, so if both the old and the
// new key exist for the same kind of state it stops with an error instead of
// merging or clobbering.
func MigrateChainID(ctx context.Context, rc *redis.Client, from, to int64) (moved int, err error) {
	if from == to {
		return 0, nil
	}

	keys := []struct{ old, new string }{
		{fmt.Sprintf("watched:%d", from), fmt.Sprintf("watched:%d", to)},
		{fmt.Sprintf("chain:%d", from), fmt.Sprintf("chain:%d", to)},
		{fmt.Sprintf("chain:%d:pending", from), fmt.Sprintf("chain:%d:pending", to)},
	}

	// Check for conflicts up front so a conflict can't leave a half-migrated state.
	for _, k := range keys {
		oldExists, err := rc.Exists(ctx, k.old).Result()
		if err != nil {
			return 0, fmt.Errorf("check %s: %w", k.old, err)
		}
		newExists, err := rc.Exists(ctx, k.new).Result()
		if err != nil {
			return 0, fmt.Errorf("check %s: %w", k.new, err)
		}
		if oldExists > 0 && newExists > 0 {
			return 0, fmt.Errorf("cannot migrate chain %d to %d: both %s and %s exist; resolve manually", from, to, k.old, k.new)
		}
	}

	for _, k := range keys {
		ok, err := rc.RenameNX(ctx, k.old, k.new).Result()
		if err != nil {
			if isNoSuchKey(err) {
				continue
			}
			return moved, fmt.Errorf("rename %s -> %s: %w", k.old, k.new, err)
		}
		if ok {
			moved++
		}
	}

	if err := rewritePendingChainID(ctx, rc, fmt.Sprintf("chain:%d:pending", to), to); err != nil {
		return moved, err
	}
	return moved, nil
}

func isNoSuchKey(err error) bool {
	return err != nil && err.Error() == "ERR no such key"
}

// rewritePendingChainID sets chain_id on every pending event under key.
func rewritePendingChainID(ctx context.Context, rc *redis.Client, key string, chainID int64) error {
	entries, err := rc.HGetAll(ctx, key).Result()
	if err != nil {
		return fmt.Errorf("read %s: %w", key, err)
	}
	for field, raw := range entries {
		var ev map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			return fmt.Errorf("decode pending %s in %s: %w", field, key, err)
		}
		ev["chain_id"], _ = json.Marshal(chainID)
		out, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		if err := rc.HSet(ctx, key, field, out).Err(); err != nil {
			return fmt.Errorf("write pending %s in %s: %w", field, key, err)
		}
	}
	return nil
}
