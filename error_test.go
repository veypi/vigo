package vigo

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestErrorCauseStaysInternalAndPreservesChain(t *testing.T) {
	cause := errors.New("database password is secret")
	err := ErrBadRequest.WithError(cause)
	if err.Message != ErrBadRequest.Message {
		t.Fatalf("public message changed: %q", err.Message)
	}
	if !errors.Is(err, cause) {
		t.Fatal("WithError must preserve the original cause")
	}
	wrapped := fmt.Errorf("decode request: %w", err)
	if !errors.Is(wrapped, cause) {
		t.Fatal("outer wrapping must retain the cause chain")
	}
	var vigoErr *Error
	if !errors.As(wrapped, &vigoErr) || vigoErr != err {
		t.Fatal("errors.As must recover the vigo error")
	}
	if !strings.Contains(err.Error(), cause.Error()) {
		t.Fatal("log form must retain the internal cause")
	}
}
