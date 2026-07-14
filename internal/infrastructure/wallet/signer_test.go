package wallet

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

func TestSignPermit_ValidSignature(t *testing.T) {
	privateKeyHex := "ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80"

	params := PermitParams{
		TokenAddress: common.HexToAddress("0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"),
		TokenName:    "USD Coin",
		TokenVersion: "2",
		ChainID:      big.NewInt(8453),
		Owner:        common.HexToAddress("0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266"),
		Spender:      common.HexToAddress("0x70997970C51812dc3A010C7d01b50e0d17dc79C8"),
		Value:        big.NewInt(1000000),
		Nonce:        big.NewInt(0),
		Deadline:     big.NewInt(1700000000),
	}

	sig, err := SignPermit(privateKeyHex, params)
	if err != nil {
		t.Fatalf("SignPermit failed: %v", err)
	}

	if sig.V != 27 && sig.V != 28 {
		t.Errorf("V should be 27 or 28, got %d", sig.V)
	}

	zeroR := [32]byte{}
	if sig.R == zeroR {
		t.Error("R should not be zero")
	}

	zeroS := [32]byte{}
	if sig.S == zeroS {
		t.Error("S should not be zero")
	}
}

func TestSignPermit_InvalidPrivateKey(t *testing.T) {
	params := PermitParams{
		TokenAddress: common.HexToAddress("0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"),
		TokenName:    "USD Coin",
		TokenVersion: "2",
		ChainID:      big.NewInt(8453),
		Owner:        common.HexToAddress("0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266"),
		Spender:      common.HexToAddress("0x70997970C51812dc3A010C7d01b50e0d17dc79C8"),
		Value:        big.NewInt(1000000),
		Nonce:        big.NewInt(0),
		Deadline:     big.NewInt(1700000000),
	}

	_, err := SignPermit("not-a-valid-key", params)
	if err == nil {
		t.Error("expected error for invalid private key")
	}
}

func TestSignPermit_Deterministic(t *testing.T) {
	privateKeyHex := "ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80"

	params := PermitParams{
		TokenAddress: common.HexToAddress("0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"),
		TokenName:    "USD Coin",
		TokenVersion: "2",
		ChainID:      big.NewInt(8453),
		Owner:        common.HexToAddress("0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266"),
		Spender:      common.HexToAddress("0x70997970C51812dc3A010C7d01b50e0d17dc79C8"),
		Value:        big.NewInt(1000000),
		Nonce:        big.NewInt(0),
		Deadline:     big.NewInt(1700000000),
	}

	sig1, err := SignPermit(privateKeyHex, params)
	if err != nil {
		t.Fatalf("SignPermit failed: %v", err)
	}

	sig2, err := SignPermit(privateKeyHex, params)
	if err != nil {
		t.Fatalf("SignPermit failed: %v", err)
	}

	if sig1.R != sig2.R || sig1.S != sig2.S || sig1.V != sig2.V {
		t.Error("signatures should be deterministic")
	}
}

func TestSignPermit_DifferentNonces(t *testing.T) {
	privateKeyHex := "ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80"

	baseParams := PermitParams{
		TokenAddress: common.HexToAddress("0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"),
		TokenName:    "USD Coin",
		TokenVersion: "2",
		ChainID:      big.NewInt(8453),
		Owner:        common.HexToAddress("0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266"),
		Spender:      common.HexToAddress("0x70997970C51812dc3A010C7d01b50e0d17dc79C8"),
		Value:        big.NewInt(1000000),
		Nonce:        big.NewInt(0),
		Deadline:     big.NewInt(1700000000),
	}

	sig1, _ := SignPermit(privateKeyHex, baseParams)

	baseParams.Nonce = big.NewInt(1)
	sig2, _ := SignPermit(privateKeyHex, baseParams)

	if sig1.R == sig2.R && sig1.S == sig2.S {
		t.Error("different nonces should produce different signatures")
	}
}

func TestSignPermit_RecoverablePublicKey(t *testing.T) {
	privateKeyHex := "ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80"
	privateKey, _ := crypto.HexToECDSA(privateKeyHex)
	expectedAddr := crypto.PubkeyToAddress(privateKey.PublicKey)

	params := PermitParams{
		TokenAddress: common.HexToAddress("0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"),
		TokenName:    "USD Coin",
		TokenVersion: "2",
		ChainID:      big.NewInt(8453),
		Owner:        common.HexToAddress("0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266"),
		Spender:      common.HexToAddress("0x70997970C51812dc3A010C7d01b50e0d17dc79C8"),
		Value:        big.NewInt(1000000),
		Nonce:        big.NewInt(0),
		Deadline:     big.NewInt(1700000000),
	}

	sig, err := SignPermit(privateKeyHex, params)
	if err != nil {
		t.Fatalf("SignPermit failed: %v", err)
	}

	domainSep := crypto.Keccak256(
		domainTypeHash.Bytes(),
		crypto.Keccak256([]byte(params.TokenName)),
		crypto.Keccak256([]byte(params.TokenVersion)),
		common.LeftPadBytes(params.ChainID.Bytes(), 32),
		common.LeftPadBytes(params.TokenAddress.Bytes(), 32),
	)

	structHash := crypto.Keccak256(
		permitTypeHash.Bytes(),
		common.LeftPadBytes(params.Owner.Bytes(), 32),
		common.LeftPadBytes(params.Spender.Bytes(), 32),
		common.LeftPadBytes(params.Value.Bytes(), 32),
		common.LeftPadBytes(params.Nonce.Bytes(), 32),
		common.LeftPadBytes(params.Deadline.Bytes(), 32),
	)

	digest := crypto.Keccak256(
		[]byte("\x19\x01"),
		domainSep,
		structHash,
	)

	rBytes := sig.R[:]
	sBytes := sig.S[:]
	sigBytes := append(rBytes, sBytes...)
	sigByte := sig.V - 27
	sigBytes = append(sigBytes, sigByte)

	recoveredPub, err := crypto.SigToPub(digest, sigBytes)
	if err != nil {
		t.Fatalf("failed to recover public key: %v", err)
	}

	recoveredAddr := crypto.PubkeyToAddress(*recoveredPub)
	if recoveredAddr != expectedAddr {
		t.Errorf("recovered address %s != expected %s", recoveredAddr, expectedAddr)
	}
}
