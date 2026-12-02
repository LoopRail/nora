package wallet

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/pkg/vault"
	"github.com/LoopRail/nora/pkg/vault/vaulttest"
)

// A widely used dev key, and a mnemonic. NOTE: the key is NOT derived from the
// mnemonic by this repo's HD path (see TestHDDerivation_PinnedCurrentAddresses).
const (
	devKey      = "ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80"
	devAddress  = "0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266"
	devMnemonic = "test test test test test test test test test test test junk"
)

func reader(fields map[string]any) vault.Reader {
	return vaulttest.NewMemory(map[string]map[string]any{"nora/master": fields})
}

func TestLoadMaster_PoolWalletFromVault(t *testing.T) {
	m, err := LoadMaster(context.Background(), reader(map[string]any{"private_key": devKey}), MasterSecret{Path: "nora/master"})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Pool.Address.Hex(); got != devAddress {
		t.Errorf("address = %s, want %s", got, devAddress)
	}
	if m.HD != nil {
		t.Error("no mnemonic field configured, HD must be nil")
	}
}

func TestLoadMaster_AcceptsPrefixAndWhitespace(t *testing.T) {
	for _, v := range []string{"0x" + devKey, "0X" + devKey, "  " + devKey + "\n", "0x" + devKey + "\n"} {
		m, err := LoadMaster(context.Background(), reader(map[string]any{"private_key": v}), MasterSecret{Path: "nora/master"})
		if err != nil || m.Pool.Address.Hex() != devAddress {
			t.Errorf("%q: %v", v, err)
		}
	}
}

func TestLoadMaster_CustomFieldNames(t *testing.T) {
	r := reader(map[string]any{"hot_key": devKey, "seed_phrase": devMnemonic})
	m, err := LoadMaster(context.Background(), r, MasterSecret{Path: "nora/master", PrivateKeyField: "hot_key", MnemonicField: "seed_phrase"})
	if err != nil {
		t.Fatal(err)
	}
	if m.Pool.Address.Hex() != devAddress {
		t.Errorf("address = %s", m.Pool.Address.Hex())
	}
	if m.HD == nil {
		t.Fatal("mnemonic field configured, HD must be loaded")
	}
	if _, err := m.HD.Derive(0, domain.EVM); err != nil {
		t.Fatal(err)
	}
}

func TestLoadMaster_MnemonicWhitespaceIsNormalised(t *testing.T) {
	messy := "  test  test test\ttest test test test test test test test\njunk \n"
	m, err := LoadMaster(context.Background(), reader(map[string]any{"private_key": devKey, "mnemonic": messy}), MasterSecret{Path: "nora/master", MnemonicField: "mnemonic"})
	if err != nil || m.HD == nil {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadMaster_Errors(t *testing.T) {
	tests := []struct {
		name   string
		fields map[string]any
		src    MasterSecret
		want   string
		is     error
	}{
		{"no path", map[string]any{"private_key": devKey}, MasterSecret{}, "not configured", nil},
		{"secret missing", nil, MasterSecret{Path: "nora/other"}, "nora/other", vault.ErrNotFound},
		{"key field missing", map[string]any{"other": "x"}, MasterSecret{Path: "nora/master"}, `field "private_key"`, vault.ErrKeyNotFound},
		{"key not a string", map[string]any{"private_key": 12345}, MasterSecret{Path: "nora/master"}, "non-empty string", nil},
		{"key empty", map[string]any{"private_key": "   "}, MasterSecret{Path: "nora/master"}, "non-empty string", nil},
		{"key not hex", map[string]any{"private_key": strings.Repeat("zz", 32)}, MasterSecret{Path: "nora/master"}, "64 hex characters", nil},
		{"key wrong length", map[string]any{"private_key": "abcd"}, MasterSecret{Path: "nora/master"}, "64 hex characters", nil},
		{"mnemonic missing", map[string]any{"private_key": devKey}, MasterSecret{Path: "nora/master", MnemonicField: "mnemonic"}, `field "mnemonic"`, vault.ErrKeyNotFound},
		{"mnemonic invalid", map[string]any{"private_key": devKey, "mnemonic": "not a real mnemonic phrase at all"}, MasterSecret{Path: "nora/master", MnemonicField: "mnemonic"}, "invalid mnemonic", nil},
	}
	for _, tt := range tests {
		var r vault.Reader = reader(tt.fields)
		if tt.fields == nil {
			r = vaulttest.NewMemory(nil)
		}
		_, err := LoadMaster(context.Background(), r, tt.src)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
			continue
		}
		if tt.is != nil && !errors.Is(err, tt.is) {
			t.Errorf("%s: err = %v, want errors.Is %v", tt.name, err, tt.is)
		}
	}
}

func TestLoadMaster_ErrorsNeverContainSecrets(t *testing.T) {
	const badKey = "SUPERSECRETNOTHEX0123456789abcdef0123456789abcdef0123456789abcdef"
	const badMnemonic = "alpha bravo charlie delta echo foxtrot golf hotel india juliet kilo lima"
	for _, fields := range []map[string]any{
		{"private_key": badKey},
		{"private_key": devKey, "mnemonic": badMnemonic},
	} {
		_, err := LoadMaster(context.Background(), reader(fields), MasterSecret{Path: "nora/master", MnemonicField: "mnemonic"})
		if err == nil {
			t.Fatal("expected an error")
		}
		for _, secret := range []string{badKey, badMnemonic, "alpha", devKey} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("error leaks %q: %v", secret[:5], err)
			}
		}
	}
}

func TestNewPoolWallet_ErrorDoesNotQuoteTheKey(t *testing.T) {
	_, err := NewPoolWallet("0xnot-a-key-SECRETFRAGMENT")
	if err == nil || strings.Contains(err.Error(), "SECRETFRAGMENT") {
		t.Errorf("err = %v", err)
	}
}

func TestMasterDestroyWipesKeyMaterial(t *testing.T) {
	m, err := LoadMaster(context.Background(), reader(map[string]any{"private_key": devKey, "mnemonic": devMnemonic}), MasterSecret{Path: "nora/master", MnemonicField: "mnemonic"})
	if err != nil {
		t.Fatal(err)
	}
	m.Destroy()
	if m.Pool.PrivateKey.D.Sign() != 0 {
		t.Error("private scalar not wiped")
	}
	for _, b := range m.HD.seed {
		if b != 0 {
			t.Fatal("HD seed not wiped")
		}
	}
	(*Master)(nil).Destroy() // must not panic
}

func TestLoadMaster_ReadsTheSecretOnce(t *testing.T) {
	counting := &countingReader{Reader: reader(map[string]any{"private_key": devKey, "mnemonic": devMnemonic})}
	if _, err := LoadMaster(context.Background(), counting, MasterSecret{Path: "nora/master", MnemonicField: "mnemonic"}); err != nil {
		t.Fatal(err)
	}
	if counting.reads != 1 {
		t.Errorf("secret read %d times, want 1", counting.reads)
	}
}

type countingReader struct {
	vault.Reader
	reads int
}

func (c *countingReader) GetSecret(ctx context.Context, path string) (map[string]any, error) {
	c.reads++
	return c.Reader.GetSecret(ctx, path)
}

// CHARACTERIZATION TEST - pins what the code does today, not what is ideal.
//
// derivationPath uses an UNHARDENED coin type (m/44'/60/0'/0/N for EVM, and
// 501 unhardened for Solana), whereas BIP-44 / SLIP-10 wallets such as MetaMask,
// Ledger and Phantom use the hardened m/44'/60'/0'/0/N. The same mnemonic
// therefore yields different addresses here than in those wallets
// (e.g. this mnemonic's standard EVM address 0 is 0xf39F...2266).
//
// Do not "fix" the path casually: any deposit address already handed out would
// no longer be derivable. If the path ever changes, it must come with a
// migration, and this test should change in the same commit on purpose.
func TestHDDerivation_PinnedCurrentAddresses(t *testing.T) {
	hd, err := NewHD(devMnemonic)
	if err != nil {
		t.Fatal(err)
	}
	pins := []struct {
		index    uint32
		evm, svm string
	}{
		{0, "0x58AA751e96778c28d7039F39564971eFE786AFfa", "F8KHS8tjS645zd7zTYo5pKLGWBrgcHBFpNS34AFLdRjq"},
		{1, "0xb84040Ce48aaE342Ec035bf4dF144F1662B4b9D0", "8as6kNHXYR8DCb4bPvr733Lz4o5PcAkLXs3cgeKZXcjz"},
		{2, "0xF06f37691d5F14b6CE1517ee1d68278b4d5Ac9D7", "WJASWquTwd7gboPYnKGs8u536XQ4ot8kC4Yyo4zeFJF"},
		{1000, "0xDbaD203Cfe04aEAE7feae2E67bF8220Fd3417E06", "8mNATtbs1iRFqQAnufWR52RLcDDN7jCgGuVRgx2E5CrV"},
		{MaxIndex, "0xb4D5F11A591856952b85EfeCB6af2f5841e47B0a", "2WwrsFK89RsBrq9Ux8TCAqXcta9FwC8taa5nMpRoXYjj"},
	}
	for _, p := range pins {
		e, err := hd.Derive(p.index, domain.EVM)
		if err != nil || string(e.Address) != p.evm {
			t.Errorf("EVM[%d] = %v, %v; pinned %s", p.index, e, err, p.evm)
		}
		s, err := hd.Derive(p.index, domain.SVM)
		if err != nil || string(s.Address) != p.svm {
			t.Errorf("SVM[%d] = %v, %v; pinned %s", p.index, s, err, p.svm)
		}
	}
}
