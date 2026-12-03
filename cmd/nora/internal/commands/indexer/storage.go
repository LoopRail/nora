package indexer

import (
	"context"
	"fmt"
	"time"

	"github.com/LoopRail/nora/cmd/nora/internal/app"
	"github.com/LoopRail/nora/internal/application"
	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/postgres"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/logger"
)

// watchSyncInterval is how often the registry is checked against the database. Wallets
// created by another process (the API) reach the registry directly, so this is the safety
// net that heals a missed write, not the main path.
const watchSyncInterval = 5 * time.Minute

// storage is what the indexer needs from Postgres: somewhere to record transfers and the
// wallets whose addresses to watch.
type storage struct {
	recorder *application.TransferRecorder
	syncer   *application.WatchListSyncer
	close    func()
}

// openStorage connects to Postgres when indexer.store_transfers is on. It returns nil, nil
// when it is off: the indexer then only logs transfers, as it always has. With it on, a
// database that is unreachable, or whose schema is behind this binary, is an error: the
// indexer must not run and silently skip storing deposits.
func openStorage(ctx context.Context, a *app.App, chains map[string]domain.Chain, registry ports.AddressRegistry) (*storage, error) {
	db := &a.Config.Storage.Database
	if !a.Config.Indexer.StoreTransfers {
		logger.Warn("indexer.store_transfers is off: transfers are only logged, not stored")
		return nil, nil
	}
	pool, err := postgres.Connect(ctx, db.GetDatabaseURL())
	if err != nil {
		return nil, fmt.Errorf("connecting to the database: %w", err)
	}

	migs, err := postgres.Migrations()
	if err == nil {
		var st postgres.Status
		if st, err = postgres.NewMigrator(pool, migs).Status(ctx); err == nil && len(st.Pending) > 0 {
			err = fmt.Errorf("the database schema is %d migration(s) behind: run `nora db migrate`", len(st.Pending))
		}
	}
	if err != nil {
		pool.Close()
		return nil, err
	}

	logger.Info("using postgres for transfers", "database", db.RedactedDatabaseURL())
	return &storage{
		recorder: application.NewTransferRecorder(postgres.NewTransferStore(pool), chains, application.DefaultRetry),
		syncer:   application.NewWatchListSyncer(postgres.NewWalletStore(pool), registry, chains),
		close:    pool.Close,
	}, nil
}
