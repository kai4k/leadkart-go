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

// Money reads order one day's rows by id (`received_on DESC, id DESC`), which is creation order only while NewV7
// mints in increasing order.
func TestNewV7_IncreasesInMintOrder(t *testing.T) {
	t.Parallel()
	prev := ids.NewV7()
	for range 1000 {
		next := ids.NewV7()
		if next.String() <= prev.String() {
			t.Fatalf("ids.NewV7 minted %s after %s: not increasing", next, prev)
		}
		prev = next
	}
}
