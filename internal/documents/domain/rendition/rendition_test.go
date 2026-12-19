package rendition_test

import (
	"crypto/sha256"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
)

func TestRendition_NewDerivesHashSizeAndKey(t *testing.T) {
	t.Parallel()
	key := rendition.Key{Kind: kind.Invoice, SourceID: "s1", SourceVersion: 2, Variant: rendition.VariantShare}
	pdf := []byte("%PDF-x")
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	r, err := rendition.New("r1", "t1", key, "INV/1", 3, pdf, 2, rendition.TriggerRequested, rendition.Author{}, at)
	require.NoError(t, err)
	want := sha256.Sum256(pdf)
	assert.Equal(t, want[:], r.SHA256())
	assert.Equal(t, int64(6), r.SizeBytes())
	assert.Equal(t, "t/t1/renditions/r1.pdf", r.ObjectKey())
	assert.Equal(t, key, r.Key())
	assert.Equal(t, 2, r.Pages())
}

func TestRendition_NewRefuses(t *testing.T) {
	t.Parallel()
	good := rendition.Key{Kind: kind.Invoice, SourceID: "s1", Variant: rendition.VariantPrint}
	at := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	bad := map[string]func() (*rendition.Rendition, error){
		"no bytes": func() (*rendition.Rendition, error) {
			return rendition.New("r1", "t1", good, "n", 1, nil, 1, rendition.TriggerRequested, rendition.Author{}, at)
		},
		"unknown variant": func() (*rendition.Rendition, error) {
			k := good
			k.Variant = "draft"
			return rendition.New("r1", "t1", k, "n", 1, []byte("x"), 1, rendition.TriggerRequested, rendition.Author{}, at)
		},
		"two authors": func() (*rendition.Rendition, error) {
			return rendition.New("r1", "t1", good, "n", 1, []byte("x"), 1, rendition.TriggerIssued,
				rendition.Author{MembershipID: "m", OperatorPersonID: "o"}, at)
		},
	}
	for name, build := range bad {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := build()
			require.ErrorIs(t, err, rendition.ErrInvalid)
		})
	}
}
