package audit_test

import (
	"io"
	"log/slog"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/audit"
)

// The clock is injected; a nil one is a wiring bug, refused at construction rather than quietly
// replaced by the wall clock (conformance design §4.11 M2).
func TestNewWriter_PanicsOnNilNow(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("NewWriter accepted a nil clock")
		}
	}()
	audit.NewWriter(nil, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
}
