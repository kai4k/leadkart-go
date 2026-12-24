package listsqlgen

import (
	"strings"
	"testing"
)

func TestSpec_ACountStatementIsCappedAndUnordered(t *testing.T) {
	t.Parallel()
	s := Spec{Table: "m.t", Tenant: "tenant_id", Filter: "  AND  x = sqlc.arg('x')"}
	got, err := s.statement(Statement{Name: "CountT", Count: true, Where: []string{"y IS NULL"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"-- name: CountT :one", "AND  y IS NULL", "AND  x = sqlc.arg('x')", "LIMIT  sqlc.arg('row_cap')::int) capped;"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "ORDER") {
		t.Errorf("a count orders nothing:\n%s", got)
	}
}
