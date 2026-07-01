package indexer

import "context"

// ChannelPublisher sends events over a Go channel.
// It is safe for concurrent use by multiple ChainIndexers.
type ChannelPublisher struct {
	ch chan TransferEvent
}

func NewChannelPublisher(buf int) *ChannelPublisher {
	return &ChannelPublisher{ch: make(chan TransferEvent, buf)}
}

func (p *ChannelPublisher) Publish(ctx context.Context, event TransferEvent) error {
	select {
	case p.ch <- event:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// C returns the receive-only end of the event channel.
func (p *ChannelPublisher) C() <-chan TransferEvent {
	return p.ch
}

// Close closes the event channel. Call only after all producers have stopped.
func (p *ChannelPublisher) Close() {
	close(p.ch)
}
