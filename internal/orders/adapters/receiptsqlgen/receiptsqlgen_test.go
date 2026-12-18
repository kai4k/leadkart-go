package receiptsqlgen

import (
	"os"
	"strings"
	"testing"
)

// The SQL file holds exactly what the generator renders between its markers: a walk statement is never edited by hand in one place only.
func TestRegion_IsWhatTheGeneratorRenders(t *testing.T) {
	t.Parallel()
	want, err := Render()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../sql/receipts.sql")
	if err != nil {
		t.Fatal(err)
	}
	got, err := region(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatal("the generated region of sql/receipts.sql is stale: run go generate ./internal/orders/adapters, then go tool sqlc generate")
	}
}

// Each sort has its walk, and the steps variant is the same walk with another last SELECT.
func TestRenderSteps_IsTheSameWalkWithAnotherTail(t *testing.T) {
	t.Parallel()
	prod, err := Render()
	if err != nil {
		t.Fatal(err)
	}
	steps, err := RenderSteps()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"WalkReceiptsByDateDesc", "WalkReceiptsByDateAsc", "WalkReceiptsByAmountDesc", "WalkReceiptsByAmountAsc"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if !strings.Contains(prod, "-- name: "+name+" :many") || !strings.Contains(steps, "-- name: "+name+"Steps :many") {
				t.Error("missing from the production or the steps rendering")
			}
		})
	}
	body := func(s string) string { head, _, _ := strings.Cut(s, "\n)\nSELECT"); return head }
	prodWalks, stepWalks := strings.Split(prod, "-- name: ")[1:5], strings.Split(steps, "-- name: ")[1:]
	for i := range prodWalks {
		if body(prodWalks[i]) != strings.Replace(body(stepWalks[i]), "Steps :many", " :many", 1) {
			t.Errorf("walk %d of the steps rendering differs from the production one before its last SELECT", i+1)
		}
	}
}

// The batch twins (the scope's walks sent in one round trip) are the shipped walks' text under another name and sqlc kind, nothing else.
func TestRender_TheBatchWalksAreTheShippedWalksUnderAnotherName(t *testing.T) {
	t.Parallel()
	all, err := Render()
	if err != nil {
		t.Fatal(err)
	}
	walks := strings.Split(all, "-- name: ")[1:]
	if len(walks) != 8 {
		t.Fatalf("%d statements, want the four walks and their four batch twins", len(walks))
	}
	for i := range 4 {
		one, batch := walks[i], walks[i+4]
		name, _, _ := strings.Cut(one, " ")
		if !strings.HasPrefix(batch, name+"Batch :batchmany\n") {
			t.Errorf("walk %d: its twin does not start %q :batchmany", i+1, name+"Batch")
		}
		if _, rest, _ := strings.Cut(one, "\n"); strings.TrimSpace(rest) != strings.TrimSpace(strings.SplitN(batch, "\n", 2)[1]) {
			t.Errorf("walk %d: the batch twin's text differs from the shipped walk's", i+1)
		}
	}
}
