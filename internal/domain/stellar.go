package domain

import (
	"encoding/base32"
	"encoding/binary"
	"github.com/LoopRail/nora/internal/consts"
	"strings"
)

const (
	stellarAccountVersion = 6 << 3  // 'G...'
	stellarMuxedVersion   = 12 << 3 // 'M...'
)

var stellarEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// crc16XModem is the checksum Stellar's strkey encoding uses.
func crc16XModem(data []byte) uint16 {
	var crc uint16
	for _, b := range data {
		crc ^= uint16(b) << 8
		for i := 0; i < 8; i++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

// decodeStrkey decodes and verifies a strkey, returning its version byte and payload.
func decodeStrkey(s string) (version byte, payload []byte, ok bool) {
	if s != strings.ToUpper(s) {
		return 0, nil, false
	}
	raw, err := stellarEncoding.DecodeString(s)
	if err != nil || len(raw) < 3 {
		return 0, nil, false
	}
	body, sum := raw[:len(raw)-2], raw[len(raw)-2:]
	if crc16XModem(body) != binary.LittleEndian.Uint16(sum) {
		return 0, nil, false
	}
	return body[0], body[1:], true
}

// IsStellarAccount reports whether s is a valid Stellar account id (G...).
func IsStellarAccount(s string) bool {
	v, p, ok := decodeStrkey(s)
	return ok && v == stellarAccountVersion && len(p) == 32
}

// IsStellarMuxed reports whether s is a valid muxed account (M...).
func IsStellarMuxed(s string) bool {
	v, p, ok := decodeStrkey(s)
	return ok && v == stellarMuxedVersion && len(p) == 40
}

// SplitStellarMuxed returns the underlying account (G...) and the 64-bit muxed
// id of an M... address.
func SplitStellarMuxed(s string) (account string, id uint64, ok bool) {
	v, p, valid := decodeStrkey(s)
	if !valid || v != stellarMuxedVersion || len(p) != 40 {
		return "", 0, false
	}
	return encodeStrkey(stellarAccountVersion, p[:32]), binary.BigEndian.Uint64(p[32:]), true
}

func encodeStrkey(version byte, payload []byte) string {
	body := append([]byte{version}, payload...)
	sum := make([]byte, 2)
	binary.LittleEndian.PutUint16(sum, crc16XModem(body))
	return stellarEncoding.EncodeToString(append(body, sum...))
}

// EncodeStellarAccount builds a G... address from a 32-byte ed25519 key.
func EncodeStellarAccount(pub []byte) string { return encodeStrkey(stellarAccountVersion, pub) }

// EncodeStellarMuxed builds an M... address from a 32-byte key and a muxed id.
func EncodeStellarMuxed(pub []byte, id uint64) string {
	payload := make([]byte, 40)
	copy(payload, pub)
	binary.BigEndian.PutUint64(payload[32:], id)
	return encodeStrkey(stellarMuxedVersion, payload)
}

// StellarPassphrase returns the network passphrase a Stellar chain id must be
// talking to, so a testnet id pointed at a mainnet Horizon (or the reverse) can be caught.
func StellarPassphrase(chainID int64) (string, bool) {
	switch chainID {
	case consts.ChainIDStellarTestnet:
		return consts.StellarPassphraseTestnet, true
	case consts.ChainIDStellarMainnet:
		return consts.StellarPassphraseMainnet, true
	}
	return "", false
}
