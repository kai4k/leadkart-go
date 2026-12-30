package adapters

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUPIQR_EncodesThePayURI(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "upi://pay?pa=acme@hdfc&pn=Acme%20%26%20Co&am=123.45&cu=INR&tn=INV%2F1",
		upiURI("acme@hdfc", "Acme & Co", 12345, "INV/1"))
	assert.NotContains(t, upiURI("a@b", "A", 0, "n"), "am=")

	png, err := UPIQR("acme@hdfc", "Acme & Co", 12345, "INV/1")
	require.NoError(t, err)
	assert.Equal(t, "\x89PNG\r\n\x1a\n", string(png[:8]))
}
