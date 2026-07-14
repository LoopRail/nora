package domain

import (
	"testing"
)

func TestAddress_Type_EVM(t *testing.T) {
	addr := Address("0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266")
	if addr.Type() != EVM {
		t.Errorf("expected EVM, got %s", addr.Type())
	}
}

func TestAddress_Type_SVM(t *testing.T) {
	addr := Address("3T11mZrZnKQ5qPLf4GJDhB5vN7KbRx5KpC8DREj9VLr9")
	if addr.Type() != SVM {
		t.Errorf("expected SVM, got %s", addr.Type())
	}
}

func TestAddress_Type_Empty(t *testing.T) {
	addr := Address("")
	if addr.Type() != EVM {
		t.Errorf("expected EVM for empty, got %s", addr.Type())
	}
}

func TestAddress_Type_Other(t *testing.T) {
	addr := Address("0xshort")
	if addr.Type() != EVM {
		t.Errorf("expected EVM fallback, got %s", addr.Type())
	}
}
