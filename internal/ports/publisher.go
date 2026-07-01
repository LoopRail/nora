package ports

import (
	"context"

	"github.com/LoopRail/nora/internal/domain"
)

// Publisher is the sink for detected transfer events.
type Publisher interface {
	Publish(ctx context.Context, event domain.TransferEvent) error
}
