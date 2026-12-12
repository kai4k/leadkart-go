package bridges

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// The placeholder fails closed: it is never the "row not found" the released path skips as stale.
func TestUnboundHeldRows_FailsClosed(t *testing.T) {
	t.Parallel()
	_, err := UnboundHeldRows{}.HeldRow(t.Context(), "t", uuid.New())
	require.ErrorIs(t, err, ErrHeldRowReaderUnbound)
	require.NotErrorIs(t, err, purchasecommand.ErrHeldRowNotFound)
}
