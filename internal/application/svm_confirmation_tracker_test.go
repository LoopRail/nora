package application

import (
	"testing"
	"time"

	"github.com/gagliardetto/solana-go/rpc"

	"github.com/LoopRail/nora/internal/domain"
)

func TestDecideSVM(t *testing.T) {
	now := time.Now()
	fresh := domain.TransferEvent{Timestamp: now.Add(-time.Minute)}
	stale := domain.TransferEvent{Timestamp: now.Add(-svmDropAfter - time.Second)}

	tests := []struct {
		name string
		ev   domain.TransferEvent
		st   *rpc.SignatureStatusesResult
		want svmAction
	}{
		{"unknown but recent", fresh, nil, svmKeep},
		{"unknown and stale", stale, nil, svmDrop},
		{"failed tx", fresh, &rpc.SignatureStatusesResult{Err: "boom"}, svmDrop},
		{"processed", fresh, &rpc.SignatureStatusesResult{ConfirmationStatus: rpc.ConfirmationStatusProcessed}, svmKeep},
		{"confirmed", fresh, &rpc.SignatureStatusesResult{ConfirmationStatus: rpc.ConfirmationStatusConfirmed}, svmKeep},
		{"finalized", fresh, &rpc.SignatureStatusesResult{ConfirmationStatus: rpc.ConfirmationStatusFinalized}, svmConfirm},
	}
	for _, tt := range tests {
		if got := decideSVM(tt.ev, tt.st, now); got != tt.want {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
}
