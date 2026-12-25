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
		Letterhead: printdoc.Letterhead{Logo: "l", Signature: "s"},
		Payment:    &printdoc.Payment{UPIQR: []byte("q")},
	}
	require.Equal(t, map[string]string{"logo.png": "file:l", "signature.png": "file:s", "upi-qr.png": "data:image/png;base64,cQ=="}, sheet.Pictures())
}
