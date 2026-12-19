package productsqlgen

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
	raw, err := os.ReadFile("../sql/product_walks.sql")
	if err != nil {
		t.Fatal(err)
	}
	got, err := region(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatal("the generated region of sql/product_walks.sql is stale: run go generate ./internal/inventory/adapters, then go tool sqlc generate")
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
	for _, name := range []string{"WalkProductsByNameAsc", "WalkProductsByOnHandDesc", "WalkProductsByOnHandAsc", "WalkProductsByStockValueDesc", "WalkProductsByNearestExpiryAsc", "WalkProductsByNearestExpiryNullsAsc"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if !strings.Contains(prod, "-- name: "+name+" :many") || !strings.Contains(steps, "-- name: "+name+"Steps :many") {
				t.Error("missing from the production or the steps rendering")
			}
		})
	}
	body := func(s string) string { head, _, _ := strings.Cut(s, "\n)\nSELECT"); return head }
	prodWalks, stepWalks := strings.Split(prod, "-- name: ")[1:], strings.Split(steps, "-- name: ")[1:]
	for i := range prodWalks {
		if body(prodWalks[i]) != strings.Replace(body(stepWalks[i]), "Steps :many", " :many", 1) {
			t.Errorf("walk %d of the steps rendering differs from the production one before its last SELECT", i+1)
		}
	}
}
