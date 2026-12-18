// Package bindtest is the one check every bound list owes ([pagination.Binding]): its own cursor opens, and a cursor of another tenant, of another list
// or of the platform's scope answers 400 invalid_cursor, so no list can stand on the position of one it was not issued for.
package bindtest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// Mint seals the list's cursor under b: the cursor shape the list's own port accepts, whatever its sort.
type Mint func(t *testing.T, b pagination.Binding) string

// Get requests the list with the cursor and answers the recording.
type Get func(cursor string) *httptest.ResponseRecorder

type bindCase struct {
	name string
	bind pagination.Binding
	ok   bool
}

// ForTenant checks a list whose cursors are bound to the caller's tenant (list is its key from lists.go, tenantID the tenant Get is called as).
func ForTenant[T ~string](t *testing.T, list string, tenantID T, mint Mint, get Get) {
	t.Helper()
	run(t, []bindCase{
		{"its own cursor", pagination.BindTenant(list, tenantID), true},
		{"another tenant's cursor", pagination.BindTenant(list, string(tenantID)+"-other"), false},
		{"another list's cursor", pagination.BindTenant(list+".other", tenantID), false},
		{"the platform's cursor", pagination.BindPlatform(list), false},
	}, mint, get)
}

// ForPlatform checks a list that is the platform's own, bound to its key only.
func ForPlatform(t *testing.T, list string, mint Mint, get Get) {
	t.Helper()
	run(t, []bindCase{
		{"its own cursor", pagination.BindPlatform(list), true},
		{"another list's cursor", pagination.BindPlatform(list + ".other"), false},
		{"a company's cursor", pagination.BindTenant(list, "a-company"), false},
	}, mint, get)
}

func run(t *testing.T, cases []bindCase, mint Mint, get Get) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := get(mint(t, c.bind))
			if c.ok {
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				return
			}
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "invalid_cursor")
		})
	}
}
