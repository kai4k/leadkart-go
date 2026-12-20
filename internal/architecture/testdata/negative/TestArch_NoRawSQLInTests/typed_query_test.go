// typed_query_test.go — companion fixture to multiline_literal_test.go: the
// same seed done the way the canon asks, through a sqlc-generated query. The
// gate must stay silent on it, so the fixture pair pins both directions — a
// gate that flagged everything would pass the negative half alone.
//
// Not compiled by any package: it lives under testdata/.

package fixture

import "testing"

func TestSeedsThroughTheGeneratedQuery(t *testing.T) {
	var q any
	var name string
	_ = q
	_ = name
	if err := insertLead(t.Context(), q, name); err != nil {
		t.Fatal(err)
	}
}

func insertLead(ctx any, q any, name string) error {
	_, err := q.Exec(ctx, name)
	return err
}
