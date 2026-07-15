package sentry

import (
	"fmt"

	"github.com/LoopRail/nora/internal/infrastructure/config"
	"github.com/LoopRail/nora/internal/infrastructure/logger"
	sentrysdk "github.com/getsentry/sentry-go"
)

// Init initializes Sentry if enabled in config.
// Returns a flush function that should be called on shutdown.
func Init(cfg config.SentryConfig) func() {
	if !cfg.Enabled || cfg.DSN == "" {
		return func() {}
	}

	err := sentrysdk.Init(sentrysdk.ClientOptions{
		Dsn:              cfg.DSN,
		Environment:      cfg.Environment,
		TracesSampleRate: cfg.TracesSampleRate,
		AttachStacktrace: true,
	})
	if err != nil {
		logger.Error("sentry init failed", "error", err)
		return func() {}
	}

	logger.Info("sentry initialized", "environment", cfg.Environment)

	return func() {
		sentrysdk.Flush(2_000_000_000) // 2 seconds
	}
}

// CaptureError sends an error to Sentry with optional tags.
func CaptureError(err error, tags map[string]string) {
	if err == nil {
		return
	}
	sentrysdk.WithScope(func(scope *sentrysdk.Scope) {
		for k, v := range tags {
			scope.SetTag(k, v)
		}
		sentrysdk.CaptureException(err)
	})
}

// CaptureMessage sends a message to Sentry at the given level.
func CaptureMessage(msg string, level sentrysdk.Level, tags map[string]string) {
	sentrysdk.WithScope(func(scope *sentrysdk.Scope) {
		scope.SetLevel(level)
		for k, v := range tags {
			scope.SetTag(k, v)
		}
		sentrysdk.CaptureMessage(msg)
	})
}

// CaptureTransferError logs an error from a specific chain context.
func CaptureTransferError(chainName string, chainID int64, err error) {
	CaptureError(err, map[string]string{
		"chain":    chainName,
		"chain_id": fmt.Sprintf("%d", chainID),
		"service":  "indexer",
	})
}
