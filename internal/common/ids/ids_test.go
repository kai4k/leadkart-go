package ids_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
)

func TestNewV7_ReturnsValidUUIDv7(t *testing.T) {
	t.Parallel()
	id := ids.NewV7()

	if id == uuid.Nil {
		t.Fatal("NewV7 returned nil UUID")
	}
	if got := id.Version(); got != 7 {
		t.Fatalf("UUID version = %d, want 7", got)
	}
}
