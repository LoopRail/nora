package application

import (
	"context"
	"testing"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/blockchain"
	"github.com/LoopRail/nora/internal/infrastructure/config"
)

func TestNewChainIndexer_PicksListenerByNetworkType(t *testing.T) {
	st, pub := newMemStore(), &recPub{}

	evm, err := NewChainIndexer(context.Background(), "base", config.ChainConfig{NetworkType: domain.EVM}, nil, pub, st, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := evm.listener.(*blockchain.EVMListener); !ok {
		t.Errorf("EVM chain got %T", evm.listener)
	}

	svm, err := NewChainIndexer(context.Background(), "sol", config.ChainConfig{NetworkType: domain.SVM}, nil, pub, st, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := svm.listener.(*blockchain.SVMListener); !ok {
		t.Errorf("SVM chain got %T", svm.listener)
	}
}

func TestNewChainIndexer_RejectsUnknownNetwork(t *testing.T) {
	_, err := NewChainIndexer(context.Background(), "x", config.ChainConfig{NetworkType: "bitcoin"}, nil, &recPub{}, newMemStore(), nil, false)
	if err == nil {
		t.Fatal("expected error for unsupported network type")
	}
}
