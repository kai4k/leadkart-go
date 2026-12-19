package textlimit_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

func TestCorrectionReason(t *testing.T) {
	t.Parallel()
	got, err := textlimit.CorrectionReason("  typed wrong ")
	require.NoError(t, err)
	require.Equal(t, "typed wrong", got)

	_, err = textlimit.CorrectionReason("   ")
	require.Error(t, err)
	_, err = textlimit.CorrectionReason(strings.Repeat("a", textlimit.CorrectionReasonMaxLen+1))
	require.ErrorIs(t, err, textlimit.ErrTooLong)
}
