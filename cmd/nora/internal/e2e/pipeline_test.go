package e2e

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LoopRail/nora/internal/application"
	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/ledger"
	"github.com/LoopRail/nora/internal/infrastructure/ledger/ledgertest"
	"github.com/LoopRail/nora/internal/infrastructure/postgres"
	"github.com/LoopRail/nora/internal/infrastructure/postgres/pgtest"
	"github.com/LoopRail/nora/internal/infrastructure/wallet"
	"github.com/LoopRail/nora/internal/ports"
	"github.com/LoopRail/nora/pkg/blnk"
	"github.com/LoopRail/nora/pkg/vault/vaulttest"
)

// pipeline is the whole deposit path with only the ledger left out: a real chain, the real
// listener and confirmation tracker, the real Redis-backed registry (on miniredis), the
// wallet service creating real HD wallets, and the real recorder writing to a real Postgres.
type pipeline struct {
	t         *testing.T
	d         *devChain
	tk        *token
	ix        *indexer
	pool      *pgxpool.Pool
	svc       *application.WalletService
	transfers *postgres.TransferStore
	wallets   *postgres.WalletStore
	chains    map[string]domain.Chain
	master    domain.MasterWallet
}

// newPipeline builds it. wrap, if given, wraps the transfer store (to inject failures).
// The indexer is created but not started, so the caller can add wallets first.
func newPipeline(t *testing.T, m mode, wrap func(ports.TransferRepository) ports.TransferRepository) *pipeline {
	t.Helper()
	d := newDevChain(t)
	tk := d.deployToken()
	ix := newIndexer(t, d, usdcToken(tk.Addr), m, 3)

	pool, _ := pgtest.NewDB(t)
	if _, err := postgres.MigrateUp(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	chains := map[string]domain.Chain{"anvil": ix.chain}
	secrets := map[string]map[string]any{"nora/acme": {"mnemonic": svcMnemonic}}
	svc := application.NewWalletService(postgres.NewWalletStore(pool), wallet.NewVaultSeeds(vaulttest.NewMemory(secrets), ""), ix.registry, chains)

	master, err := svc.CreateMaster(context.Background(), application.CreateMasterInput{
		Name: "acme", ProjectRef: "acme", Network: domain.EVM, Purpose: domain.MasterCustody, SecretRef: "nora/acme", Chains: []string{"anvil"},
	})
	if err != nil {
		t.Fatal(err)
	}

	var transfers ports.TransferRepository = postgres.NewTransferStore(pool)
	if wrap != nil {
		transfers = wrap(transfers)
	}
	ix.handle(application.NewTransferRecorder(transfers, chains, application.RetryPolicy{Initial: 10 * time.Millisecond, Max: 50 * time.Millisecond}))

	return &pipeline{t: t, d: d, tk: tk, ix: ix, pool: pool, svc: svc, transfers: postgres.NewTransferStore(pool),
		wallets: postgres.NewWalletStore(pool), chains: chains, master: master}
}

func (p *pipeline) start() {
	p.t.Helper()
	p.ix.startAndWaitReady()
	p.tk.mint(addrOf(devKeys[1]), usdc(1000)) // fund the payer; nobody watches the payer
}

func (p *pipeline) wallet(owner string) domain.Wallet {
	p.t.Helper()
	w, err := p.svc.CreateWallet(context.Background(), domain.NewWallet{MasterID: p.master.ID, OwnerRef: owner})
	if err != nil {
		p.t.Fatal(err)
	}
	// The backend owns the ledger balance; nora is told where to credit.
	if err := p.wallets.SetLedgerBalance(context.Background(), w.ID, "USDC", "bln_"+owner); err != nil {
		p.t.Fatal(err)
	}
	return w
}

// crediter is the real crediter talking to a fake Blnk server over HTTP.
func (p *pipeline) crediter(srv *ledgertest.Server) *application.LedgerCrediter {
	p.t.Helper()
	c, err := blnk.New(blnk.Config{Host: srv.URL, APIKey: "k", TimeoutSeconds: 5})
	if err != nil {
		p.t.Fatal(err)
	}
	return application.NewLedgerCrediter(p.transfers, p.wallets, ledger.NewBlnk(c, ""), p.chains)
}

// stored waits for the deposit to be in Postgres and returns it.
func (p *pipeline) stored(rcptLogIndex uint, txHash common.Hash, want domain.TransferStatus) domain.Transfer {
	p.t.Helper()
	var got domain.Transfer
	waitFor(p.t, 15*time.Second, fmt.Sprintf("the transfer to be %s in Postgres", want), func() bool {
		tr, err := p.transfers.GetTransfer(context.Background(), anvilChainID, txHash.Hex(), rcptLogIndex)
		if err != nil {
			return false
		}
		got = tr
		return tr.Status == want
	})
	return got
}

func (p *pipeline) rows() int {
	var n int
	p.pool.QueryRow(context.Background(), `SELECT count(*) FROM transfers`).Scan(&n)
	return n
}

func TestPipeline_ADepositFlowsFromTheChainIntoPostgres(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		p := newPipeline(t, m, nil)
		w := p.wallet("user-1")
		p.start()

		rcpt := p.tk.transfer(devKeys[1], common.HexToAddress(w.Address), usdc(25))
		logIdx := rcpt.Logs[0].Index

		// Seen: recorded as pending, with exactly what the chain said.
		tr := p.stored(logIdx, rcpt.TxHash, domain.TransferPending)
		if tr.WalletID != w.ID || tr.MasterID != p.master.ID || tr.Symbol != "USDC" || tr.Direction != domain.Incoming ||
			tr.Amount.Cmp(big.NewInt(25_000_000)) != 0 || tr.To != w.Address || tr.From != string(lower(addrOf(devKeys[1]))) ||
			tr.BlockNumber != rcpt.BlockNumber.Uint64() || tr.BlockHash != rcpt.BlockHash.Hex() || tr.Credited() {
			t.Fatalf("pending transfer = %+v", tr)
		}
		if tr.LedgerReference != fmt.Sprintf("deposit:%d:%s:%d", anvilChainID, rcpt.TxHash.Hex(), logIdx) {
			t.Errorf("ledger reference = %s", tr.LedgerReference)
		}

		// Deep enough: the same row is promoted to confirmed, not duplicated.
		p.d.mine(3)
		conf := p.stored(logIdx, rcpt.TxHash, domain.TransferConfirmed)
		if conf.ID != tr.ID || conf.ConfirmedAt == nil {
			t.Fatalf("confirmed transfer = %+v (first was %s)", conf, tr.ID)
		}

		// Live feed, gap fill and the confirmation tracker all reported it: still one row.
		time.Sleep(700 * time.Millisecond)
		if n := p.rows(); n != 1 {
			t.Errorf("%d rows after repeated reports, want exactly 1", n)
		}
		if errs := p.ix.sinkErrors(); len(errs) != 0 {
			t.Errorf("storing events failed: %v", errs)
		}

		// The ledger hand-off: the confirmed deposit is credited once, to the user's balance,
		// from the outside world, for exactly the amount the chain recorded.
		blnkSrv := ledgertest.New(t)
		cr := p.crediter(blnkSrv)
		if n, err := cr.CreditPending(context.Background()); err != nil || n != 1 {
			t.Fatalf("credited %d, %v", n, err)
		}
		txns := blnkSrv.Transactions()
		if len(txns) != 1 || txns[0].Source != "@world" || txns[0].Destination != "bln_user-1" || txns[0].Currency != "USDC" ||
			txns[0].PreciseAmount != "25000000" || txns[0].Precision != 1_000_000 || txns[0].Reference != conf.LedgerReference {
			t.Fatalf("ledger transactions = %+v", txns)
		}
		done := p.stored(logIdx, rcpt.TxHash, domain.TransferConfirmed)
		if !done.Credited() || done.LedgerTransactionID != txns[0].ID {
			t.Errorf("the transfer was not marked credited with the ledger's id: %+v", done)
		}
		if n, _ := cr.CreditPending(context.Background()); n != 0 || len(blnkSrv.Transactions()) != 1 {
			t.Errorf("a second run credited %d (ledger has %d transactions)", n, len(blnkSrv.Transactions()))
		}
	})
}

func TestPipeline_OnlyOurWalletsAreStored_AndNewOnesAreWatchedLive(t *testing.T) {
	p := newPipeline(t, modeWS, nil)
	p.start()

	// An address added by hand (as `nora watch` does) is watched but is not a wallet of ours:
	// its deposit is seen and quietly not stored, and does not disturb the pipeline.
	stranger := addrOf(devKeys[4])
	p.ix.watch(stranger.Hex())
	p.tk.transfer(devKeys[1], stranger, usdc(7))
	p.ix.waitEvent("the stranger's deposit", func(e domain.TransferEvent) bool { return e.To == lower(stranger) })

	// A wallet created while the indexer is already running is picked up with no restart.
	w := p.wallet("user-late")
	rcpt := p.tk.transfer(devKeys[1], common.HexToAddress(w.Address), usdc(3))
	tr := p.stored(rcpt.Logs[0].Index, rcpt.TxHash, domain.TransferPending)

	if tr.WalletID != w.ID || tr.Amount.Int64() != 3_000_000 {
		t.Errorf("transfer = %+v", tr)
	}
	if n := p.rows(); n != 1 {
		t.Errorf("%d rows; the stranger's deposit must not be stored", n)
	}
	if errs := p.ix.sinkErrors(); len(errs) != 0 {
		t.Errorf("an address that is not ours must not be an error: %v", errs)
	}
}

// failFirst fails the first n Record calls, as a database that is briefly down would.
type failFirst struct {
	ports.TransferRepository
	remaining atomic.Int32
	attempts  atomic.Int32
}

func (f *failFirst) Record(ctx context.Context, ev domain.TransferEvent, symbol string) (ports.RecordResult, error) {
	f.attempts.Add(1)
	if f.remaining.Add(-1) >= 0 {
		return ports.RecordResult{}, errors.New("connection refused")
	}
	return f.TransferRepository.Record(ctx, ev, symbol)
}

func TestPipeline_ADatabaseOutageDoesNotLoseADeposit(t *testing.T) {
	var flaky *failFirst
	p := newPipeline(t, modeWS, func(r ports.TransferRepository) ports.TransferRepository {
		flaky = &failFirst{TransferRepository: r}
		flaky.remaining.Store(5)
		return flaky
	})
	w := p.wallet("user-1")
	p.start()

	rcpt := p.tk.transfer(devKeys[1], common.HexToAddress(w.Address), usdc(9))
	tr := p.stored(rcpt.Logs[0].Index, rcpt.TxHash, domain.TransferPending)
	if tr.Amount.Int64() != 9_000_000 {
		t.Errorf("transfer = %+v", tr)
	}
	if flaky.attempts.Load() < 6 {
		t.Errorf("%d attempts; the first five failed and must have been retried", flaky.attempts.Load())
	}
	if errs := p.ix.sinkErrors(); len(errs) != 0 {
		t.Errorf("the outage was survived, so nothing should be reported as lost: %v", errs)
	}
}

// If the ledger answers but the reply is lost, the transfer stays uncredited; the retry finds
// the transaction the ledger already has, so the user is credited once.
func TestPipeline_ALostLedgerReplyNeverCreditsTwice(t *testing.T) {
	p := newPipeline(t, modeWS, nil)
	w := p.wallet("user-1")
	p.start()
	rcpt := p.tk.transfer(devKeys[1], common.HexToAddress(w.Address), usdc(5))
	p.d.mine(3)
	p.stored(rcpt.Logs[0].Index, rcpt.TxHash, domain.TransferConfirmed)

	blnkSrv := ledgertest.New(t)
	blnkSrv.LoseNextReplies(1)
	cr := p.crediter(blnkSrv)
	if n, err := cr.CreditPending(context.Background()); err == nil || n != 0 {
		t.Fatalf("first run: credited %d, err %v; the lost reply must be an error", n, err)
	}
	if tr := p.stored(rcpt.Logs[0].Index, rcpt.TxHash, domain.TransferConfirmed); tr.Credited() {
		t.Fatal("marked credited though the reply never arrived")
	}
	if n, err := cr.CreditPending(context.Background()); err != nil || n != 1 {
		t.Fatalf("retry: credited %d, %v", n, err)
	}
	if got := len(blnkSrv.Transactions()); got != 1 {
		t.Errorf("%d ledger transactions, want exactly 1", got)
	}
}
