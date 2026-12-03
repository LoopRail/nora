package blockchain

import (
	"errors"
	"strings"
	"testing"

	"github.com/LoopRail/nora/internal/domain"
)

func TestScrubRemovesAPIKeysFromErrorText(t *testing.T) {
	chain := domain.Chain{RPC: domain.RPC{
		HTTP: "https://devnet.helius-rpc.com/?api-key=SECRETKEY123",
		WSS:  "wss://node.example/ws/SECRETKEY456",
	}}
	msg := `Post "https://devnet.helius-rpc.com/?api-key=SECRETKEY123": dial tcp: lookup failed; ws dial wss://node.example/ws/SECRETKEY456: refused`
	got := scrub(msg, chain)
	if strings.Contains(got, "SECRETKEY") {
		t.Errorf("a key survived scrubbing: %s", got)
	}
	if !strings.Contains(got, "https://devnet.helius-rpc.com") || !strings.Contains(got, "wss://node.example") {
		t.Errorf("hosts should stay so the error is still useful: %s", got)
	}
	if scrub("nothing sensitive", domain.Chain{}) != "nothing sensitive" {
		t.Error("text without URLs must be unchanged")
	}
}

func TestReportFailErrScrubs(t *testing.T) {
	r := &report{chain: domain.Chain{RPC: domain.RPC{HTTP: "https://rpc.example/v2/KEY999"}}}
	r.failErr("rpc", "cannot connect", errors.New(`Post "https://rpc.example/v2/KEY999": EOF`))
	if len(r.checks) != 1 || strings.Contains(r.checks[0].Detail, "KEY999") {
		t.Errorf("checks = %+v", r.checks)
	}
}
