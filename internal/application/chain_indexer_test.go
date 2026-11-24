package application

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/LoopRail/nora/internal/domain"
)

type fakeListener struct {
	started chan context.Context
	err     error
}

func (f *fakeListener) Start(ctx context.Context) error {
	f.started <- ctx
	<-ctx.Done()
	return f.err
}

func TestChainIndexer_RunsTheListenerWithItsContext(t *testing.T) {
	l := &fakeListener{started: make(chan context.Context, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	ci := NewChainIndexer(ctx, "base", domain.Chain{ChainID: 8453, NetworkType: domain.EVM}, l)

	done := make(chan struct{})
	go func() { ci.Start(); close(done) }()

	select {
	case got := <-l.started:
		if got != ctx {
			t.Error("the listener must run with the indexer's context so it stops on shutdown")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("listener never started")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not return after the context was cancelled")
	}
}

func TestChainIndexer_ListenerErrorIsContainedNotPropagated(t *testing.T) {
	l := &fakeListener{started: make(chan context.Context, 1), err: errors.New("rpc down")}
	ctx, cancel := context.WithCancel(context.Background())
	ci := NewChainIndexer(ctx, "sol", domain.Chain{NetworkType: domain.SVM}, l)

	done := make(chan struct{})
	go func() { ci.Start(); close(done) }() // must not panic or block on the error
	<-l.started
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Start blocked after the listener failed")
	}
}
