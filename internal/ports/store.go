package ports

import (
	"context"

	"github.com/LoopRail/nora/internal/domain"
)

type BlockStore interface {
	LoadLastBlock(ctx context.Context, chainID int64) (uint64, error)
	SaveLastBlock(ctx context.Context, chainID int64, block uint64) error
	SavePending(ctx context.Context, chainID int64, event domain.TransferEvent) error
	LoadPending(ctx context.Context, chainID int64) ([]domain.TransferEvent, error)
	DeletePending(ctx context.Context, chainID int64, txHash string, logIndex uint) error
	Stats(ctx context.Context) (blocks, pendingSets int64, err error)
	ClearChainState(ctx context.Context, chainID int64) error
}

type AddressRegistry interface {
	AddAddress(ctx context.Context, chainID int64, address string) error
	RemoveAddress(ctx context.Context, chainID int64, address string) error
	HasAddress(ctx context.Context, chainID int64, addr string) (bool, error)
	ListAddresses(ctx context.Context, chainID int64) ([]string, error)
}

type StatusUpdater interface {
	SetRunning(chainID int64)
	SetScanning(chainID int64, headBlock, lastBlock uint64)
	SetError(chainID int64, err string)
}
