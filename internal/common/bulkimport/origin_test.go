package bulkimport_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// A record's provenance is its import and a source key no ledger refuses: 1 to 200 runes, never
// blank, never holding U+0000 (no Postgres text value holds it).
func TestNewOrigin_RefusesBlankLongAndNUL(t *testing.T) {
	t.Parallel()
	imp := uuid.MustParse("0190c000-0000-7000-8000-000000000001")
	for name, key := range map[string]string{
		"one rune":          "K",
		"200 runes":         strings.Repeat("ā", bulkimport.MaxSourceKeyRunes),
		"spaces inside":     "SUP 001",
		"a non-Latin key":   "आपूर्ति-1",
		"leading and after": " K1 ",
	} {
		o, err := bulkimport.NewOrigin(imp, key)
		require.NoError(t, err, name)
		require.Equal(t, bulkimport.Origin{ImportID: imp, SourceKey: key}, o, name)
	}
	for name, key := range map[string]string{
		"empty":     "",
		"blank":     "   ",
		"201 runes": strings.Repeat("ā", bulkimport.MaxSourceKeyRunes+1),
		"NUL":       "K\x001",
	} {
		_, err := bulkimport.NewOrigin(imp, key)
		require.ErrorIs(t, err, bulkimport.ErrInvalidOrigin, name)
	}
	_, err := bulkimport.NewOrigin(uuid.Nil, "K1")
	require.ErrorIs(t, err, bulkimport.ErrInvalidOrigin, "an origin names its import")
}
