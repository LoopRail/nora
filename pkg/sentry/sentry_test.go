package sentry

import (
	"errors"
	"testing"

	sentrysdk "github.com/getsentry/sentry-go"

	"github.com/LoopRail/nora/internal/infrastructure/config"
)

func TestInit_DisabledOrMissingDSNIsNoop(t *testing.T) {
	for _, cfg := range []config.SentryConfig{
		{},
		{Enabled: true}, // no DSN
		{Enabled: false, DSN: "https://k@example.invalid/1"},
	} {
		flush := Init(cfg)
		if flush == nil {
			t.Fatalf("Init(%+v) returned nil flush", cfg)
		}
		flush()
	}
}

func TestCaptureHelpersAreSafeWithoutInit(t *testing.T) {
	CaptureError(nil, nil)
	CaptureError(errors.New("x"), map[string]string{"a": "b"})
	CaptureMessage("msg", sentrysdk.LevelInfo, nil)
	CaptureTransferError("base", 8453, errors.New("boom"))
}
