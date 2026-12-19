package kind_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
)

func TestParse(t *testing.T) {
	t.Parallel()
	got, err := kind.Parse("job-work-challan")
	require.NoError(t, err)
	assert.Equal(t, kind.JobWorkChallan, got)

	_, err = kind.Parse("Invoice")
	require.ErrorIs(t, err, kind.ErrUnknown)
}
