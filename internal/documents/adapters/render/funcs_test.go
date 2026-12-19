package render

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFuncs_MoneyIndianGrouping(t *testing.T) {
	t.Parallel()
	for paise, want := range map[int64]string{
		12345678: "₹1,23,456.78", 5: "₹0.05", -150: "-₹1.50", 0: "₹0.00",
		100000: "₹1,000.00", 1234567890: "₹1,23,45,678.90", math.MinInt64: "-₹92,23,37,20,36,85,47,758.08",
	} {
		assert.Equal(t, want, money(paise), "%d", paise)
	}
}

func TestFuncs_Formats(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "18%", bps(1800))
	assert.Equal(t, "2.5%", bps(250))
	assert.Equal(t, "03/27", month("2027-03"))
	assert.Equal(t, "17 Dec 2026", date("2026-12-17"))
	assert.Equal(t, "soon", date("soon"))
	assert.Equal(t, "Delhi", stateName("07"))
	assert.Equal(t, "zz", stateName("zz"))
	assert.Equal(t, "Rupees One Only", words(100))
	assert.Empty(t, words(-1))
}

func TestUPIQR_EncodesThePayURI(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "upi://pay?pa=acme@hdfc&pn=Acme%20%26%20Co&am=123.45&cu=INR&tn=INV%2F1",
		upiURI("acme@hdfc", "Acme & Co", 12345, "INV/1"))
	assert.NotContains(t, upiURI("a@b", "A", 0, "n"), "am=")

	png, err := upiQR("acme@hdfc", "Acme & Co", 12345, "INV/1")
	require.NoError(t, err)
	assert.Equal(t, "\x89PNG\r\n\x1a\n", string(png[:8]))
}
