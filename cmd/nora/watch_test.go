package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
)

const (
	solAddr     = "7xLk17EQQ5KLDLDe44wCmupJKJjTGd8hs3eSVVhCx932"
	stellarAddr = "GA5ZSEJYB37JRC5AVCIA5MOP4RHTM335X2KGX3IHOJAPP5RE34K4KZVN"
	evmAddr     = "0xF39Fd6e51aad88F6F4ce6aB8827279cffFb92266"
)

func watchConfig(t *testing.T) (string, *miniredis.Miniredis) {
	t.Helper()
	e := newE2EEnv(t) // evm 31337, solana 800000001, stellar 800000100, all against miniredis
	// The fixture pre-seeds a watched address per chain for the indexer tests; start these from empty.
	for _, id := range []int64{31337, 800000001, 800000100} {
		e.redis.Del(fmt.Sprintf("watched:%d", id))
	}
	return e.configPath, e.redis
}

func TestWatch_AddListRemoveRoundTrip(t *testing.T) {
	cfg, mr := watchConfig(t)

	out, _, err := runWallet(t, cfg, "watch", "add", "800000001", solAddr)
	if err != nil || !strings.Contains(out, "watching "+solAddr) {
		t.Fatalf("add: %q, %v", out, err)
	}
	if ok, _ := mr.SIsMember("watched:800000001", solAddr); !ok {
		t.Error("the address is not in Redis exactly as given (Solana is case-sensitive)")
	}

	out, _, err = runWallet(t, cfg, "watch", "list", "800000001")
	if err != nil || !strings.Contains(out, solAddr) {
		t.Fatalf("list: %q, %v", out, err)
	}

	if out, _, err = runWallet(t, cfg, "watch", "rm", "800000001", solAddr); err != nil || !strings.Contains(out, "no longer watching") {
		t.Fatalf("rm: %q, %v", out, err)
	}
	if out, _, _ = runWallet(t, cfg, "watch", "list", "800000001"); !strings.Contains(out, "no watched addresses") {
		t.Errorf("list after rm: %q", out)
	}
}

func TestWatch_EVMAddressesAreStoredLowerCased(t *testing.T) {
	cfg, mr := watchConfig(t)
	if _, _, err := runWallet(t, cfg, "watch", "add", "31337", evmAddr); err != nil {
		t.Fatal(err)
	}
	if ok, _ := mr.SIsMember("watched:31337", strings.ToLower(evmAddr)); !ok {
		t.Error("EVM address should be stored lower-cased")
	}
}

func TestWatch_RejectsBadInputWithAnErrorNotSilence(t *testing.T) {
	cfg, mr := watchConfig(t)
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"chain id is not a number", []string{"watch", "add", "base", evmAddr}, "invalid chain_id"},
		{"trailing junk in chain id", []string{"watch", "add", "31337abc", evmAddr}, "invalid chain_id"},
		{"unknown chain id", []string{"watch", "add", "99999", evmAddr}, "not configured"},
		{"unknown chain id on list", []string{"watch", "list", "99999"}, "not configured"},
		{"evm: too short", []string{"watch", "add", "31337", "0x1234"}, "not a valid EVM address"},
		{"evm: not hex", []string{"watch", "add", "31337", "0x" + strings.Repeat("zz", 20)}, "not a valid EVM address"},
		{"evm: missing 0x", []string{"watch", "add", "31337", strings.TrimPrefix(evmAddr, "0x")}, "not a valid EVM address"},
		{"evm address on a solana chain", []string{"watch", "add", "800000001", evmAddr}, "not a valid Solana address"},
		{"solana address on an evm chain", []string{"watch", "add", "31337", solAddr}, "not a valid EVM address"},
		{"stellar: a solana address", []string{"watch", "add", "800000100", solAddr}, "not a valid Stellar account"},
		{"stellar: corrupted checksum", []string{"watch", "add", "800000100", stellarAddr[:55] + "A"}, "not a valid Stellar account"},
	}
	for _, tt := range tests {
		out, errOut, err := runWallet(t, cfg, tt.args...)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
		}
		if strings.Contains(out+errOut, "Usage:") {
			t.Errorf("%s: a runtime failure must not print usage", tt.name)
		}
	}
	for _, key := range []string{"watched:31337", "watched:800000001", "watched:800000100", "watched:99999"} {
		if mr.Exists(key) {
			members, _ := mr.Members(key)
			t.Errorf("%s was created by a rejected command: %v", key, members)
		}
	}
}

func TestWatch_StellarAccountAccepted(t *testing.T) {
	cfg, _ := watchConfig(t)
	if _, _, err := runWallet(t, cfg, "watch", "add", "800000100", stellarAddr); err != nil {
		t.Errorf("a valid Stellar account was rejected: %v", err)
	}
}

func TestWatch_ListOutputIsSortedAndSeparatedFromLogs(t *testing.T) {
	cfg, _ := watchConfig(t)
	for _, a := range []string{"0x" + strings.Repeat("b", 40), "0x" + strings.Repeat("a", 40)} {
		if _, _, err := runWallet(t, cfg, "watch", "add", "31337", a); err != nil {
			t.Fatal(err)
		}
	}
	out, _, err := runWallet(t, cfg, "watch", "list", "31337")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Index(out, strings.Repeat("a", 40)) > strings.Index(out, strings.Repeat("b", 40)) {
		t.Errorf("list is not sorted: %q", out)
	}
	if strings.Contains(out, "level=") {
		t.Errorf("log lines polluted stdout: %q", out)
	}
}
