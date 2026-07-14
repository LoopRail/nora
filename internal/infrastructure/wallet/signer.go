package wallet

import (
	"crypto/ecdsa"
	"encoding/hex"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

var (
	// keccak256("EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)")
	domainTypeHash = common.HexToHash("0x8b73c3c69bb8fe3d512ecc4cf759cc79239f7b179b0ffacaa9a75d522b39400f")

	// keccak256("Permit(address owner,address spender,uint256 value,uint256 nonce,uint256 deadline)")
	permitTypeHash = common.HexToHash("0x6e71edae12b1b97f4d1f60370fef10105fa2faae0126114a169c64845d6126c9")
)

// PermitParams holds everything needed to build and sign an EIP-2612 permit.
type PermitParams struct {
	TokenAddress common.Address
	TokenName    string // e.g. "USD Coin"
	TokenVersion string // e.g. "2"
	ChainID      *big.Int
	Owner        common.Address // the deposit address
	Spender      common.Address // the pool wallet address
	Value        *big.Int       // amount to approve, raw uint256
	Nonce        *big.Int       // from token.nonces(owner)
	Deadline     *big.Int       // unix timestamp
}

// PermitSignature is passed to the pool wallet which calls
// token.permit(owner, spender, value, deadline, v, r, s) on-chain.
type PermitSignature struct {
	V uint8
	R [32]byte
	S [32]byte
}

// SignPermit produces an EIP-2612 off-chain permit signature.
// The deposit wallet signs — no ETH required at the deposit address.
// The pool wallet submits the permit + transferFrom on-chain.
func SignPermit(privateKeyHex string, p PermitParams) (*PermitSignature, error) {
	privateKey, err := crypto.HexToECDSA(privateKeyHex)
	if err != nil {
		return nil, fmt.Errorf("wallet: permit signing failed: %w", err)
	}

	domainSep := crypto.Keccak256(
		domainTypeHash.Bytes(),
		crypto.Keccak256([]byte(p.TokenName)),
		crypto.Keccak256([]byte(p.TokenVersion)),
		common.LeftPadBytes(p.ChainID.Bytes(), 32),
		common.LeftPadBytes(p.TokenAddress.Bytes(), 32),
	)

	structHash := crypto.Keccak256(
		permitTypeHash.Bytes(),
		common.LeftPadBytes(p.Owner.Bytes(), 32),
		common.LeftPadBytes(p.Spender.Bytes(), 32),
		common.LeftPadBytes(p.Value.Bytes(), 32),
		common.LeftPadBytes(p.Nonce.Bytes(), 32),
		common.LeftPadBytes(p.Deadline.Bytes(), 32),
	)

	digest := crypto.Keccak256(
		[]byte("\x19\x01"),
		domainSep,
		structHash,
	)

	sig, err := crypto.Sign(digest, privateKey)
	if err != nil {
		return nil, fmt.Errorf("wallet: permit signing failed: %w", err)
	}

	var r, s [32]byte
	copy(r[:], sig[:32])
	copy(s[:], sig[32:64])

	return &PermitSignature{
		V: sig[64] + 27,
		R: r,
		S: s,
	}, nil
}

func privateKeyToECDSA(hexKey string) (*ecdsa.PrivateKey, error) {
	keyBytes, err := hex.DecodeString(hexKey)
	if err != nil {
		return nil, err
	}
	return crypto.ToECDSA(keyBytes)
}
