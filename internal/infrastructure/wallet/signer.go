package wallet

import (
	"math/big"

	"github.com/ethereum/go-ethereum/common"
)

var (
	// keccak256("EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)")
	domainTypeHash = common.HexToHash("0x8b73c3c69bb8fe3d512ecc4cf759cc79239f7b179b0ffacaa9a75d522b39400f")

	// keccak256("Permit(address owner,address spender,uint256 value,uint256 nonce,uint256 deadline)")
	permitTypeHash = common.HexToHash("0x6e71edae12b1b97f4d1f60370fef10105fa2faae0126114a169c64845d6126c9")
)

// PermitParams holds everything needed to build and sign an EIP-2612 permit.
// TokenName and TokenVersion come from the token contract (USDC = "USD Coin", "2").
// Nonce must be fetched from the token contract for the owner address before signing.
// Deadline is a unix timestamp — recommend now + 30 minutes.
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
// // The pool wallet submits the permit + transferFrom on-chain.
// func SignPermit(wallet *domain.DerivedWallet, p PermitParams) (*PermitSignature, error) {
// 	// Step 1: domain separator (unique per token + chain)
// 	domainSep := crypto.Keccak256Hash(
// 		domainTypeHash[:],
// 		crypto.Keccak256([]byte(p.TokenName)),    // keccak256(name)
// 		crypto.Keccak256([]byte(p.TokenVersion)), // keccak256(version)
// 		common.LeftPadBytes(p.ChainID.Bytes(), 32),
// 		common.LeftPadBytes(p.TokenAddress.Bytes(), 32),
// 	)
//
// 	// Step 2: struct hash
// 	structHash := crypto.Keccak256Hash(
// 		permitTypeHash[:],
// 		common.LeftPadBytes(p.Owner.Bytes(), 32),
// 		common.LeftPadBytes(p.Spender.Bytes(), 32),
// 		common.LeftPadBytes(p.Value.Bytes(), 32),
// 		common.LeftPadBytes(p.Nonce.Bytes(), 32),
// 		common.LeftPadBytes(p.Deadline.Bytes(), 32),
// 	)
//
// 	// Step 3: final EIP-712 digest → "\x19\x01" + domainSep + structHash
// 	digest := crypto.Keccak256Hash(
// 		[]byte("\x19\x01"),
// 		domainSep[:],
// 		structHash[:],
// 	)
//
// 	privateKey, err := domain.PrivateKeyFromEVM(wallet.PrivateKey)
// 	if err != nil {
// 		return nil, fmt.Errorf("wallet: permit signing failed: %w", err)
// 	}
//
// 	// Step 4: sign with deposit wallet private key
// 	sig, err := crypto.Sign(digest.Bytes(), wallet.PrivateKey)
// 	if err != nil {
// 		return nil, fmt.Errorf("wallet: permit signing failed: %w", err)
// 	}
//
// 	// go-ethereum returns [R || S || V] where V is 0 or 1
// 	// EIP-2612 expects V = 27 or 28
// 	var r, s [32]byte
// 	copy(r[:], sig[:32])
// 	copy(s[:], sig[32:64])
//
// 	return &PermitSignature{
// 		V: sig[64] + 27,
// 		R: r,
// 		S: s,
// 	}, nil
// }
