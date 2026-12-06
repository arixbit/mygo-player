//go:build js && wasm

package player

import (
	"errors"
	"testing"
)

func TestWASMReportsUnsupported(t *testing.T) {
	if p, err := New(); p != nil || !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("New() = %v, %v; want nil, ErrUnsupported", p, err)
	}
	if err := Load(); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("Load() = %v; want ErrUnsupported", err)
	}
	if path, err := LibraryPath(); path != "" || !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("LibraryPath() = %q, %v; want empty path, ErrUnsupported", path, err)
	}
}
