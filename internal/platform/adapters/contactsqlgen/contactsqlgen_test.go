package contactsqlgen_test

import (
	"os"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/platform/adapters/contactsqlgen"
)

// The SQL file holds exactly what the generator renders between its markers: a walk statement is never edited by hand in one place only.
func TestRegion_IsWhatTheGeneratorRenders(t *testing.T) {
	t.Parallel()
	want, err := contactsqlgen.Render()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../sql/unverified_contacts.sql")
	if err != nil {
		t.Fatal(err)
	}
	got, _, _, err := contactsqlgen.Region(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatal("the generated region of sql/unverified_contacts.sql is stale: run go generate ./internal/platform/adapters, then go tool sqlc generate")
	}
}

// The steps variant is the production walk with another last SELECT: both name the same four statements, and the walk before the last SELECT is the same text.
func TestRenderSteps_IsTheSameWalkWithAnotherTail(t *testing.T) {
	t.Parallel()
	prod, err := contactsqlgen.Render()
	if err != nil {
		t.Fatal(err)
	}
	steps, err := contactsqlgen.RenderSteps()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ListContactsOldest", "ListContactsNewest", "ListContactsByCallback", "ListContactsByName"} {
		if !strings.Contains(prod, "-- name: "+name+" :many") || !strings.Contains(steps, "-- name: "+name+"Steps :many") {
			t.Errorf("%s is missing from the production or the steps rendering", name)
		}
	}
	if strings.Count(prod, "WITH RECURSIVE walk AS (") != 4 || strings.Count(steps, "WITH RECURSIVE walk AS (") != 4 {
		t.Error("each rendering holds four walks")
	}
	body := func(s string) string { return s[:strings.Index(s, "\n)\nSELECT")] }
	if body(prod) != strings.Replace(body(steps), "ListContactsOldestSteps", "ListContactsOldest", 1) {
		t.Error("the first walk of the steps rendering differs from the production one before its last SELECT")
	}
}
