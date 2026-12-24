package companylicence_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence"
)

func TestLicence_ExpectVersionRefusesAStaleEdit(t *testing.T) {
	t.Parallel()
	l := newLicence(t, fields())
	require.NoError(t, l.ExpectVersion(1))
	require.NoError(t, l.Edit(fields(), at))
	require.ErrorIs(t, l.ExpectVersion(1), companylicence.ErrVersionConflict)
}
