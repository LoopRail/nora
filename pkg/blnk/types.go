package blnk

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

// Time is a timestamp that tolerates what Blnk actually sends: null, an empty
// string, RFC 3339 with or without fractional seconds, or a zone-less
// date-time. On the way out it is written as UTC with second precision, which
// is the format Blnk documents ("2006-01-02T15:04:05Z").
type Time struct{ time.Time }

// NewTime wraps t.
func NewTime(t time.Time) *Time { return &Time{t} }

func (t Time) MarshalJSON() ([]byte, error) {
	if t.IsZero() {
		return []byte("null"), nil
	}
	return json.Marshal(t.UTC().Truncate(time.Second).Format("2006-01-02T15:04:05Z07:00"))
}

func (t *Time) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		t.Time = time.Time{}
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02"} {
		if parsed, err := time.Parse(layout, s); err == nil {
			t.Time = parsed
			return nil
		}
	}
	return fmt.Errorf("blnk: unrecognised timestamp %q", s)
}

// PrecisionForDecimals returns the `precision` multiplier for a token with the
// given number of decimals: 6 -> 1_000_000. With precise_amount in the token's
// base units (e.g. USDC micro-units), this keeps ledger amounts identical to
// on-chain amounts.
func PrecisionForDecimals(decimals int) (int64, error) {
	if decimals < 0 || decimals > 18 {
		return 0, errors.New("blnk: decimals must be between 0 and 18")
	}
	p := int64(1)
	for i := 0; i < decimals; i++ {
		p *= 10
	}
	return p, nil
}

// positive reports whether v is a non-nil, strictly positive integer.
func positive(v *big.Int) bool { return v != nil && v.Sign() > 0 }
