package contactsqlgen_test

import (
	"flag"
	"os"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/platform/adapters/contactsqlgen"
)

var update = flag.Bool("update", false, "rewrite the generated region of sql/unverified_contacts.sql")

const sqlFile = "../sql/unverified_contacts.sql"

// The SQL file holds exactly what the generator renders between its markers: a walk statement is never edited by hand in one place only.
func TestRegion(t *testing.T) {
	t.Parallel()
	want, err := contactsqlgen.Render()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(sqlFile)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	begin, end := strings.Index(text, contactsqlgen.Begin), strings.Index(text, contactsqlgen.End)
	if begin < 0 || end < begin {
		t.Fatalf("the SQL file has no %q ... %q region", contactsqlgen.Begin, contactsqlgen.End)
	}
	got := text[begin+len(contactsqlgen.Begin)+1 : end]
	if got == want {
		return
	}
	if *update {
		out := text[:begin+len(contactsqlgen.Begin)+1] + want + text[end:]
		if err := os.WriteFile(sqlFile, []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatal("the generated region of sql/unverified_contacts.sql is stale: run go test ./internal/platform/adapters/contactsqlgen -run TestRegion -update, then go tool sqlc generate")
}
