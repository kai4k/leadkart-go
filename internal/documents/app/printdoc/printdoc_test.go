package printdoc_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
)

func TestSheet_PicturesAreOnlyTheOnesItHas(t *testing.T) {
	t.Parallel()
	assert.Empty(t, printdoc.Sheet{}.Pictures())

	sheet := printdoc.Sheet{
		Letterhead: printdoc.Letterhead{Logo: &printdoc.Image{PNG: []byte("l")}, Signature: &printdoc.Image{PNG: []byte("s")}},
		Payment:    &printdoc.Payment{UPIQR: []byte("q")},
	}
	require.Equal(t, map[string][]byte{"logo.png": []byte("l"), "signature.png": []byte("s"), "upi-qr.png": []byte("q")}, sheet.Pictures())
}
