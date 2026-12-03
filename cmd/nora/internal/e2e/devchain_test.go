package e2e

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	_ "embed"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"
)

// Real-chain tests run against Anvil (Foundry), a real EVM node, so the indexer is
// exercised against genuine JSON-RPC, WebSocket subscriptions, receipts, block
// hashes and re-orgs instead of canned responses. They need `anvil` on PATH (or
// in ~/.foundry/bin, or named by $NORA_ANVIL) and are skipped otherwise and
// with -short.
//
// The contracts live in testdata/contracts. To rebuild the committed .bin/.abi:
//
//	cd cmd/nora/internal/e2e/testdata/contracts && solc --bin --abi --optimize --overwrite -o . TestToken.sol Emitter.sol

//go:embed testdata/contracts/TestToken.bin
var testTokenBin string

//go:embed testdata/contracts/TestToken.abi
var testTokenABI string

//go:embed testdata/contracts/Emitter.bin
var emitterBin string

//go:embed testdata/contracts/Emitter.abi
var emitterABI string

const anvilChainID = 31337

// Anvil's well-known development accounts (derived from the "test test ... junk" mnemonic).
var devKeys = func() []*ecdsa.PrivateKey {
	hex := []string{
		"ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80",
		"59c6995e998f97a5a0044966f0945389dc9e86dae88c7a8412f4603b6b78690d",
		"5de4111afa1a4b94908f83103eb1f1706367c2e68ca870fc3fb9a804cdab365a",
		"7c852118294e51e653712a81e05800f419141751be58f605c371e15141b007a6",
		"47e179ec197488593b187f80a00eb0da91f1b9d0b13f8733639f19c30a34926a",
	}
	keys := make([]*ecdsa.PrivateKey, len(hex))
	for i, h := range hex {
		k, err := crypto.HexToECDSA(h)
		if err != nil {
			panic(err)
		}
		keys[i] = k
	}
	return keys
}()

func addrOf(k *ecdsa.PrivateKey) common.Address { return crypto.PubkeyToAddress(k.PublicKey) }

func findAnvil(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("real-chain tests skipped with -short")
	}
	if p := os.Getenv("NORA_ANVIL"); p != "" {
		return p
	}
	if p, err := exec.LookPath("anvil"); err == nil {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil {
		p := filepath.Join(home, ".foundry", "bin", "anvil")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	t.Skip("anvil not found (install Foundry, or set NORA_ANVIL) - skipping real-chain test")
	return ""
}

// devChain is a running Anvil node plus helpers to deploy contracts and send
// real signed transactions.
type devChain struct {
	t       *testing.T
	HTTPURL string
	WSURL   string
	client  *ethclient.Client
	rpc     *rpc.Client
	chainID *big.Int
	tokenAB abi.ABI
	emitAB  abi.ABI
}

func newDevChain(t *testing.T) *devChain {
	t.Helper()
	bin := findAnvil(t)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	ctx, cancel := context.WithCancel(context.Background())
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, "--port", fmt.Sprint(port), "--chain-id", fmt.Sprint(anvilChainID), "--silent")
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start anvil: %v", err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })

	d := &devChain{t: t, HTTPURL: fmt.Sprintf("http://127.0.0.1:%d", port), WSURL: fmt.Sprintf("ws://127.0.0.1:%d", port), chainID: big.NewInt(anvilChainID)}

	deadline := time.Now().Add(10 * time.Second)
	for {
		if resp, err := http.Post(d.HTTPURL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"eth_chainId","params":[]}`)); err == nil {
			resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("anvil did not start: %s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}

	if d.rpc, err = rpc.Dial(d.HTTPURL); err != nil {
		t.Fatal(err)
	}
	d.client = ethclient.NewClient(d.rpc)
	t.Cleanup(d.rpc.Close)

	if d.tokenAB, err = abi.JSON(strings.NewReader(testTokenABI)); err != nil {
		t.Fatal(err)
	}
	if d.emitAB, err = abi.JSON(strings.NewReader(emitterABI)); err != nil {
		t.Fatal(err)
	}
	return d
}

func (d *devChain) ctx() context.Context {
	c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	d.t.Cleanup(cancel)
	return c
}

// call performs a raw JSON-RPC call (anvil_*, evm_* extensions).
func (d *devChain) call(result any, method string, args ...any) {
	d.t.Helper()
	if err := d.rpc.CallContext(d.ctx(), result, method, args...); err != nil {
		d.t.Fatalf("%s: %v", method, err)
	}
}

func (d *devChain) head() uint64 {
	d.t.Helper()
	n, err := d.client.BlockNumber(d.ctx())
	if err != nil {
		d.t.Fatal(err)
	}
	return n
}

// mine produces n empty blocks.
func (d *devChain) mine(n uint64) {
	d.t.Helper()
	d.call(nil, "anvil_mine", hexutil.EncodeUint64(n))
}

func (d *devChain) setBalance(a common.Address, wei *big.Int) {
	d.t.Helper()
	d.call(nil, "anvil_setBalance", a, hexutil.EncodeBig(wei))
}

func (d *devChain) blockHash(n uint64) common.Hash {
	d.t.Helper()
	h, err := d.client.HeaderByNumber(d.ctx(), new(big.Int).SetUint64(n))
	if err != nil {
		d.t.Fatal(err)
	}
	return h.Hash()
}

// send signs and sends a legacy transaction and waits for it to be mined. A
// transaction that reverts fails the test, unless wantRevert.
func (d *devChain) send(key *ecdsa.PrivateKey, to *common.Address, data []byte, wantRevert bool) *types.Receipt {
	d.t.Helper()
	ctx := d.ctx()
	nonce, err := d.client.PendingNonceAt(ctx, addrOf(key))
	if err != nil {
		d.t.Fatal(err)
	}
	// Price from the block's base fee plus a fixed tip. (SuggestGasPrice is derived
	// from recent tips, so paying a multiple of it makes the price double every
	// transaction.)
	head, err := d.client.HeaderByNumber(ctx, nil)
	if err != nil {
		d.t.Fatal(err)
	}
	price := new(big.Int).Mul(head.BaseFee, big.NewInt(2))
	price.Add(price, big.NewInt(1_000_000_000))
	tx, err := types.SignNewTx(key, types.LatestSignerForChainID(d.chainID), &types.LegacyTx{
		Nonce: nonce, GasPrice: price, Gas: 3_000_000, To: to, Data: data,
	})
	if err != nil {
		d.t.Fatal(err)
	}
	if err := d.client.SendTransaction(ctx, tx); err != nil {
		d.t.Fatalf("send: %v", err)
	}
	rcpt, err := d.waitMined(ctx, tx.Hash())
	if err != nil {
		d.t.Fatal(err)
	}
	if wantRevert == (rcpt.Status == types.ReceiptStatusSuccessful) {
		d.t.Fatalf("receipt status = %d, wantRevert = %v", rcpt.Status, wantRevert)
	}
	return rcpt
}

// waitMined polls for the receipt of a transaction Anvil has already auto-mined.
func (d *devChain) waitMined(ctx context.Context, h common.Hash) (*types.Receipt, error) {
	for {
		if r, err := d.client.TransactionReceipt(ctx, h); err == nil {
			return r, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (d *devChain) deploy(key *ecdsa.PrivateKey, bin string) common.Address {
	d.t.Helper()
	rcpt := d.send(key, nil, common.FromHex(strings.TrimSpace(bin)), false)
	if rcpt.ContractAddress == (common.Address{}) {
		d.t.Fatal("deployment returned no contract address")
	}
	return rcpt.ContractAddress
}

// token is a deployed TestToken.
type token struct {
	d    *devChain
	Addr common.Address
}

func (d *devChain) deployToken() *token {
	return &token{d: d, Addr: d.deploy(devKeys[0], testTokenBin)}
}

func (tk *token) tx(key *ecdsa.PrivateKey, method string, args ...any) *types.Receipt {
	tk.d.t.Helper()
	data, err := tk.d.tokenAB.Pack(method, args...)
	if err != nil {
		tk.d.t.Fatal(err)
	}
	return tk.d.send(key, &tk.Addr, data, false)
}

func (tk *token) mint(to common.Address, v int64) *types.Receipt {
	return tk.tx(devKeys[0], "mint", to, big.NewInt(v))
}

func (tk *token) transfer(from *ecdsa.PrivateKey, to common.Address, v int64) *types.Receipt {
	return tk.tx(from, "transfer", to, big.NewInt(v))
}

func (tk *token) balanceOf(a common.Address) *big.Int {
	tk.d.t.Helper()
	data, _ := tk.d.tokenAB.Pack("balanceOf", a)
	out, err := tk.d.client.CallContract(tk.d.ctx(), ethCall(tk.Addr, data), nil)
	if err != nil {
		tk.d.t.Fatal(err)
	}
	return new(big.Int).SetBytes(out)
}

// USDC amounts in base units (6 decimals).
func usdc(whole float64) int64 { return int64(whole * 1_000_000) }

func ethCall(to common.Address, data []byte) ethereum.CallMsg {
	return ethereum.CallMsg{To: &to, Data: data}
}

// bigOneUSDC18 is 1 USDC in the 18-decimal precision Arc's emitter uses.
func bigOneUSDC18() *big.Int {
	return new(big.Int).Mul(big.NewInt(1_000_000), big.NewInt(1_000_000_000_000))
}
