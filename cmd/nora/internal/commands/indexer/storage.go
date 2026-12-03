package indexer

import (
	"context"
	"fmt"
	"time"

	"github.com/LoopRail/nora/cmd/nora/internal/app"
	"github.com/LoopRail/nora/internal/application"
	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/ledger"
	"github.com/LoopRail/nora/internal/infrastructure/postgres"
	"github.com/LoopRail/nora/internal/infrastructure/sentry"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/logger"
)

// watchSyncInterval is how often the registry is checked against the database. Wallets
// created by another process (the API) reach the registry directly, so this is the safety
// net that heals a missed write, not the main path.
const watchSyncInterval = 5 * time.Minute

// creditInterval is how often confirmed deposits are handed to the ledger.
const creditInterval = 5 * time.Second

// storage is what the indexer needs from Postgres: somewhere to record transfers and the
// wallets whose addresses to watch.
type storage struct {
	recorder *application.TransferRecorder
	syncer   *application.WatchListSyncer
	// crediter is nil when the ledger is disabled: deposits are then stored but not credited.
	crediter *application.LedgerCrediter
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
	transfers, wallets := postgres.NewTransferStore(pool), postgres.NewWalletStore(pool)
	st := &storage{
		recorder: application.NewTransferRecorder(transfers, chains, application.DefaultRetry),
		syncer:   application.NewWatchListSyncer(wallets, registry, chains),
		close:    pool.Close,
	}

	if !a.Config.Ledger.Enabled {
		logger.Warn("ledger.enabled is off: confirmed deposits are stored but not credited")
		return st, nil
	}
	client, err := a.Config.OpenLedger()
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("opening the ledger: %w", err)
	}
	st.crediter = application.NewLedgerCrediter(transfers, wallets, ledger.NewBlnk(client, a.Config.Ledger.DepositSource), chains)
	st.crediter.OnError = func(err error) { sentry.CaptureError(err, map[string]string{"component": "ledger_crediter"}) }
	return st, nil
}
