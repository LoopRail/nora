package indexer

import "context"

// Publisher is the sink for detected transfer events.
type Publisher interface {
	Publish(ctx context.Context, event TransferEvent) error
}
