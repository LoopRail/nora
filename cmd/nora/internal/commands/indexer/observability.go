package indexer

import (
	"io"
	"os"

	"github.com/LoopRail/nora/cmd/nora/internal/app"
	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/grafana"
	"github.com/LoopRail/nora/internal/infrastructure/sentry"
	"github.com/LoopRail/nora/pkg/logger"
	"github.com/LoopRail/nora/pkg/loki"
)

// setupObservability starts error reporting and log shipping if they are configured.
// The returned function flushes both and must be deferred by the caller.
func setupObservability(a *app.App) (cleanup func()) {
	sc := a.Config.Observability.Sentry
	flushSentry := sentry.Init(sentry.Options{
		Enabled: sc.Enabled, DSN: sc.DSN, Environment: sc.Environment, TracesSampleRate: sc.TracesSampleRate,
	})

	var closeLoki func()
	if a.Config.Observability.Loki.Enabled && a.Config.Observability.Loki.URL != "" {
		if lokiWriter := loki.NewWriter(a.Config.Observability.Loki.URL, "nora-indexer"); lokiWriter != nil {
			logger.SetGlobal(logger.New(logger.Config{
				Level:   logger.LevelInfo,
				Writers: []io.Writer{os.Stdout, lokiWriter},
				JSON:    a.Config.Indexer.LogJSON,
			}))
			closeLoki = lokiWriter.Close
			logger.Info("loki writer connected", "url", a.Config.Observability.Loki.URL)
		}
	}

	return func() {
		if closeLoki != nil {
			closeLoki() // flush logs first, then error reports (reverse of start-up)
		}
		flushSentry()
	}
}

// pushDashboard publishes the per-chain Grafana dashboard. Failure is not fatal.
func pushDashboard(a *app.App, chains map[string]domain.Chain) {
	if !a.Config.Observability.Grafana.Enabled {
		return
	}
	gc := a.Config.Observability.Grafana
	gf := grafana.NewClient(grafana.Options{URL: gc.URL, APIKey: gc.APIKey})
	if err := gf.PushDashboard(chains); err != nil {
		logger.Warn("grafana dashboard push failed (non-fatal)", "error", err)
	}
}
