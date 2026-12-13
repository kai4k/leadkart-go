package subscribers_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
)

// The three maker relink handlers are replay-safe (a link clears the wait with the maker), and a nil
// subscriber registers none.
func TestMakerRelinkHandlers_AreThreeAndReplaySafe(t *testing.T) {
	t.Parallel()
	require.Empty(t, subscribers.MakerRelinkHandlers(nil))
	hs := subscribers.MakerRelinkHandlers(relinkSub(&recordingLinker{}))
	require.Len(t, hs, 3)
	names := messaging.ReplaySafeHandlerNames(hs)
	for _, want := range []string{subscribers.HandlerMakerRelink, subscribers.HandlerMakerRelinkProducts, subscribers.HandlerMakerRelinkBatches} {
		require.True(t, slices.Contains(names, want), "%s is replay-safe", want)
	}
}
