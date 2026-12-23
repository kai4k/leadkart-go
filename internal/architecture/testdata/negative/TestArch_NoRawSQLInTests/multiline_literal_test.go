// multiline_literal_test.go — negative fixture for TestArch_NoRawSQLInTests.
//
// The shape the gate must catch: a raw literal opened on line 19, with the
// statement on the line after it. The line-scanning filter this fixture was
// written against inspected only lines holding a quote character, so it never
// saw this file at all.
//
// Not compiled by any package: it lives under testdata/.

package fixture

import "testing"

func TestSeedsThroughRawSQL(t *testing.T) {
	var pool any
	var name string
	_ = pool
	_ = name
	_, err := pool.Exec(t.Context(), `
		INSERT INTO crm.leads (name) VALUES ($1)`, name)
	if err != nil {
		t.Fatal(err)
	}
}
