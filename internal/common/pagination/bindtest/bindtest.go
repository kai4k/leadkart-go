// Package bindtest is the one check every bound list owes ([pagination.Binding]): the cursor the list's own handler issues opens on the list's next
// request, and a cursor of another tenant (or person), of another list or of the platform's scope answers 400 invalid_cursor, so no list can stand
// on the position of one it was not issued for, and no mint site can bind a key or a scope its own port does not decode.
package bindtest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// Mint seals a cursor of the shape the list's own port accepts (whatever its sort) under b: the foreign cursors the list must refuse.
type Mint func(t *testing.T, b pagination.Binding) string

// Get requests the list with the cursor and answers the recording.
type Get func(cursor string) *httptest.ResponseRecorder

// Page1 reads the list's first page through its real handler, over rows beyond one page, and answers the `next_cursor` the list itself issued
// (see [NextCursor]): the cursor its own query mints, never one the test seals. A list whose cursor is minted by its Postgres reader has no
// handler-level mint a fake can stand for: it passes nil here and its mint is held by the integration test of that reader (which pages through its own
// cursor) and by the architecture test that every key has a decode site and a mint site of one scope (internal/architecture, list keys: a naming check,
// see its doc for what it cannot see).
type Page1 func(t *testing.T) string

type bindCase struct {
	name string
	bind pagination.Binding
}

// NextCursor is the `next_cursor` of a list's JSON answer.
func NextCursor(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var body struct {
		NextCursor string `json:"next_cursor"` //nolint:tagliatelle // the API names it so
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	return body.NextCursor
}

// ForTenant checks a list whose cursors are bound to the caller's tenant (list is its key from lists.go, tenantID the tenant Get is called as).
func ForTenant[T ~string](t *testing.T, list string, tenantID T, page1 Page1, mint Mint, get Get) {
	t.Helper()
	run(t, page1, pagination.BindTenant(list, tenantID), []bindCase{
		{"another tenant's cursor", pagination.BindTenant(list, string(tenantID)+"-other")},
		{"another list's cursor", pagination.BindTenant(list+".other", tenantID)},
		{"the platform's cursor", pagination.BindPlatform(list)},
	}, mint, get)
}

// ForPerson checks a list whose cursors are bound to the person asking (personID the person Get is called as).
func ForPerson[T ~string](t *testing.T, list string, personID T, page1 Page1, mint Mint, get Get) {
	t.Helper()
	run(t, page1, pagination.BindPerson(list, personID), []bindCase{
		{"another person's cursor", pagination.BindPerson(list, string(personID)+"-other")},
		{"another list's cursor", pagination.BindPerson(list+".other", personID)},
		{"a company's cursor", pagination.BindTenant(list, personID)},
	}, mint, get)
}

// ForPlatform checks a list that is the platform's own, bound to its key only.
func ForPlatform(t *testing.T, list string, page1 Page1, mint Mint, get Get) {
	t.Helper()
	run(t, page1, pagination.BindPlatform(list), []bindCase{
		{"another list's cursor", pagination.BindPlatform(list + ".other")},
		{"a company's cursor", pagination.BindTenant(list, "a-company")},
	}, mint, get)
}

func run(t *testing.T, page1 Page1, own pagination.Binding, foreign []bindCase, mint Mint, get Get) {
	t.Helper()
	t.Run("its own cursor, sealed by the test", func(t *testing.T) {
		rec := get(mint(t, own))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	})
	if page1 != nil {
		t.Run("the cursor the list issued", func(t *testing.T) {
			next := page1(t)
			require.NotEmpty(t, next, "the first page has no next_cursor: the list's handler, over more rows than a page, issued none")
			rec := get(next)
			require.Equal(t, http.StatusOK, rec.Code, "the list refuses the cursor it issued itself: "+rec.Body.String())
		})
	}
	for _, c := range foreign {
		t.Run(c.name, func(t *testing.T) {
			rec := get(mint(t, c.bind))
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "invalid_cursor")
		})
	}
}

// Opens is the check of a list whose cursor its query handler mints over a reader the test injects (the handler is the mint, the fake only
// supplies rows): the next_cursor the page issued opens under the list's own binding, so the mint names the list's key and the caller's scope.
// The port's decode of that key is held by [ForTenant] (or ForPerson, ForPlatform) and by the architecture test of the list keys.
func Opens(t *testing.T, next string, b pagination.Binding) pagination.Cursor {
	t.Helper()
	require.NotEmpty(t, next, "the page has no next_cursor: the handler, over more rows than a page, issued none")
	c, err := pagination.Decode(next, b)
	require.NoError(t, err, "the list does not open the cursor it issued itself")
	return c
}

// OpensFor is [Opens] for a list whose port decodes with [pagination.DecodeFor] (a sorted list, or one keyed by a number or a text): the issued cursor
// opens under the list's binding, the sort it names and the value kind its port expects, so a mint that carries another kind of value, or another sort,
// fails here and not in production.
func OpensFor(t *testing.T, next string, b pagination.Binding, key string, kind pagination.ValueKind) pagination.Cursor {
	t.Helper()
	require.NotEmpty(t, next, "the page has no next_cursor: the handler, over more rows than a page, issued none")
	c, err := pagination.DecodeFor(next, b, key, kind)
	require.NoError(t, err, "the list does not open the cursor it issued itself, under sort %q and its value kind", key)
	return c
}
