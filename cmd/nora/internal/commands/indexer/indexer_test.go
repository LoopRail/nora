package indexer

import (
	"context"
	"math/big"
	"sync"
	"testing"
	"time"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/pubsub"
)

func TestEventProcessor_DrainsBufferedEventsAfterClose(t *testing.T) {
	pub := pubsub.NewChannelPublisher(10)
	for i := 0; i < 5; i++ {
		_ = pub.Publish(context.Background(), domain.TransferEvent{TxHash: "0x", Amount: big.NewInt(1), Status: domain.Pending})
	}

	var wg sync.WaitGroup
	startEventProcessor(&wg, pub)
	pub.Close()

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("processor did not exit after the channel closed")
	}
	if n := len(pub.C()); n != 0 {
		t.Errorf("%d events left undrained", n)
	}
}

// Producers must be able to finish publishing before the channel is closed;
// this mirrors the shutdown order in runIndexer.
func TestShutdownOrder_NoSendOnClosedChannel(t *testing.T) {
	pub := pubsub.NewChannelPublisher(1000)
	var producers, processor sync.WaitGroup
	startEventProcessor(&processor, pub)

	ctx, cancel := context.WithCancel(context.Background())
	for i := 0; i < 8; i++ {
		producers.Add(1)
		go func() {
			defer producers.Done()
			for ctx.Err() == nil {
				_ = pub.Publish(ctx, domain.TransferEvent{TxHash: "0x", Amount: big.NewInt(1)})
			}
		}()
	}

	time.Sleep(50 * time.Millisecond)
	cancel()
	producers.Wait() // producers stop first...
	pub.Close()      // ...then the channel closes (no panic)
	processor.Wait() // ...then the processor drains and exits
}

func TestConfirmationTrackerStarter_RunsAndStops(t *testing.T) {
	stopped := make(chan struct{})
	ct := trackerFunc(func(ctx context.Context) error {
		<-ctx.Done()
		close(stopped)
		return nil
	})

	var wg sync.WaitGroup
	ctx, cancel := context.WithCancel(context.Background())
	startConfirmationTracker(&wg, ctx, "test", ct)
	cancel()
	wg.Wait()

	select {
	case <-stopped:
	default:
		t.Error("tracker was not stopped via ctx")
	}
}

type trackerFunc func(context.Context) error

func (f trackerFunc) Start(ctx context.Context) error { return f(ctx) }
