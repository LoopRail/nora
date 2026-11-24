package blnk

import (
	"encoding/json"
	"testing"
	"time"
)

func TestTimeUnmarshal(t *testing.T) {
	ok := []struct {
		in   string
		want string
	}{
		{`"2026-11-24T10:30:00Z"`, "2026-11-24T10:30:00Z"},
		{`"2026-11-24T10:30:00.123456789Z"`, "2026-11-24T10:30:00.123456789Z"},
		{`"2026-11-24T10:30:00+01:00"`, "2026-11-24T10:30:00+01:00"},
		{`"2026-11-24T10:30:00"`, "2026-11-24T10:30:00Z"}, // zone-less
		{`"2026-11-24"`, "2026-11-24T00:00:00Z"},
	}
	for _, tt := range ok {
		var tm Time
		if err := json.Unmarshal([]byte(tt.in), &tm); err != nil {
			t.Errorf("%s: %v", tt.in, err)
			continue
		}
		if got := tm.Format(time.RFC3339Nano); got != tt.want {
			t.Errorf("%s -> %s, want %s", tt.in, got, tt.want)
		}
	}
	for _, in := range []string{`null`, `""`} {
		tm := Time{time.Now()}
		if err := json.Unmarshal([]byte(in), &tm); err != nil || !tm.IsZero() {
			t.Errorf("%s: err=%v zero=%v", in, err, tm.IsZero())
		}
	}
	var bad Time
	if err := json.Unmarshal([]byte(`"yesterday"`), &bad); err == nil {
		t.Error("garbage timestamp must be an error")
	}
}

func TestTimeMarshalIsUTCSecondPrecision(t *testing.T) {
	loc := time.FixedZone("x", 3600)
	b, err := json.Marshal(NewTime(time.Date(2026, 11, 24, 11, 30, 0, 999_000_000, loc)))
	if err != nil || string(b) != `"2026-11-24T10:30:00Z"` {
		t.Errorf("got %s, %v", b, err)
	}
	if b, _ := json.Marshal(Time{}); string(b) != "null" {
		t.Errorf("zero time = %s, want null", b)
	}
	// pointer fields with omitempty vanish when nil
	var req struct {
		T *Time `json:"t,omitempty"`
	}
	if b, _ := json.Marshal(req); string(b) != "{}" {
		t.Errorf("nil *Time = %s", b)
	}
}

func TestPrecisionForDecimals(t *testing.T) {
	for _, tt := range []struct {
		d    int
		want int64
	}{{0, 1}, {2, 100}, {6, 1_000_000}, {7, 10_000_000}, {18, 1_000_000_000_000_000_000}} {
		got, err := PrecisionForDecimals(tt.d)
		if err != nil || got != tt.want {
			t.Errorf("PrecisionForDecimals(%d) = %d, %v", tt.d, got, err)
		}
	}
	for _, d := range []int{-1, 19, 100} {
		if _, err := PrecisionForDecimals(d); err == nil {
			t.Errorf("PrecisionForDecimals(%d) must fail (would overflow int64)", d)
		}
	}
}
