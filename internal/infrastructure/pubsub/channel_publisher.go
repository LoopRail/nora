package pubsub

import (
	"context"

	"github.com/LoopRail/nora/internal/domain"
)

// ChannelPublisher sends events over a Go channel.
// It is safe for concurrent use by multiple ChainIndexers.
type ChannelPublisher struct {
	ch chan domain.TransferEvent
}

func NewChannelPublisher(buf int) *ChannelPublisher {
	return &ChannelPublisher{ch: make(chan domain.TransferEvent, buf)}
}

func (p *ChannelPublisher) Publish(ctx context.Context, event domain.TransferEvent) error {
	select {
	case p.ch <- event:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// C returns the receive-only end of the event channel.
func (p *ChannelPublisher) C() <-chan domain.TransferEvent {
	return p.ch
}

// Close closes the event channel. Call only after all producers have stopped.
func (p *ChannelPublisher) Close() {
	close(p.ch)
}
