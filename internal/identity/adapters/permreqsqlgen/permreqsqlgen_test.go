package permreqsqlgen

import (
	"os"
	"testing"
)

// The SQL file holds what the generator renders: a hand edit inside the markers fails here.
func TestSQLFileIsGenerated(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../sql/permission_requests.sql")
	if err != nil {
		t.Fatal(err)
	}
	want, err := Replace(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if want != string(raw) {
		t.Fatal("sql/permission_requests.sql differs from the generator: go generate ./internal/identity/adapters")
	}
}
