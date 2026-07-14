package pubsub

import (
	"context"
	"math/big"
	"testing"
	"time"

	"github.com/LoopRail/nora/internal/domain"
)

func TestChannelPublisher_PublishAndReceive(t *testing.T) {
	pub := NewChannelPublisher(10)
	defer pub.Close()

	event := domain.TransferEvent{
		TxHash:   "0xabc123",
		ChainID:  8453,
		From:     "0x1111",
		To:       "0x2222",
		Amount:   big.NewInt(1000000),
		BlockNum: 100,
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := pub.Publish(ctx, event); err != nil {
		t.Fatalf("Publish failed: %v", err)
	}

	select {
	case received := <-pub.C():
		if received.TxHash != event.TxHash {
			t.Errorf("tx hash: got %s, want %s", received.TxHash, event.TxHash)
		}
		if received.ChainID != event.ChainID {
			t.Errorf("chain id: got %d, want %d", received.ChainID, event.ChainID)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for event")
	}
}

func TestChannelPublisher_MultipleEvents(t *testing.T) {
	pub := NewChannelPublisher(10)
	defer pub.Close()

	count := 5
	for i := 0; i < count; i++ {
		event := domain.TransferEvent{
			TxHash:  "0x" + string(rune('a'+i)),
			ChainID: 8453,
		}
		ctx := context.Background()
		if err := pub.Publish(ctx, event); err != nil {
			t.Fatalf("Publish %d failed: %v", i, err)
		}
	}

	for i := 0; i < count; i++ {
		select {
		case <-pub.C():
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for event %d", i)
		}
	}
}

func TestChannelPublisher_ContextCancelled(t *testing.T) {
	pub := NewChannelPublisher(0)
	defer pub.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	event := domain.TransferEvent{TxHash: "0xabc"}
	err := pub.Publish(ctx, event)
	if err == nil {
		t.Error("expected error when context cancelled")
	}
}

func TestChannelPublisher_Close(t *testing.T) {
	pub := NewChannelPublisher(10)
	pub.Close()

	_, ok := <-pub.C()
	if ok {
		t.Error("channel should be closed")
	}
}
