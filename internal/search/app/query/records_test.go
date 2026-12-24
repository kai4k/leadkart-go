package query

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

func found(kind string, shapes Shape, perm string) Group {
	return Group{
		Kind: kind, Shapes: shapes, Permissions: []string{perm},
		Search: func(context.Context, tenancy.ID, Shape, string, int) ([]Hit, error) {
			return []Hit{{ID: kind + "-1"}, {ID: kind + "-2"}}, nil
		},
	}
}

func kinds(r Records) []string {
	out := []string{}
	for _, g := range r.Groups {
		out = append(out, g.Kind)
	}
	return out
}

func TestRecordSearch_AsksOnlyPermittedGroupsOfTheShape_InOrder(t *testing.T) {
	t.Parallel()
	h := NewRecordsHandler([]Group{
		found("leads", ShapeText, "leads"),
		found("cheques", ShapeNumber, "payments"), // wrong shape
		found("orders", ShapeText, "orders"),      // not held
		found("products", ShapeText, "stock"),
	}, nil)
	got, _ := h.Handle(t.Context(), RecordsQuery{Q: "rahul", Limit: 1, Holds: func(p string) bool { return p != "orders" }})
	if want := []string{"leads", "products"}; !slices.Equal(kinds(got), want) || got.Partial {
		t.Fatalf("got %v partial=%v, want %v", kinds(got), got.Partial, want)
	}
	if n := len(got.Groups[0].Hits); n != 1 {
		t.Fatalf("hits = %d, want the limit", n)
	}
}

func TestRecordSearch_LeavesOutSlowAndFailedGroups(t *testing.T) {
	t.Parallel()
	slow := found("slow", ShapeText, "p")
	slow.Search = func(ctx context.Context, _ tenancy.ID, _ Shape, _ string, _ int) ([]Hit, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	broken := found("broken", ShapeText, "p")
	broken.Search = func(context.Context, tenancy.ID, Shape, string, int) ([]Hit, error) {
		return nil, errors.New("boom")
	}
	var failed []string
	h := NewRecordsHandler([]Group{slow, broken, found("ok", ShapeText, "p")},
		func(_ context.Context, kind string, _ error) { failed = append(failed, kind) })
	h.timeout = 10 * time.Millisecond
	got, _ := h.Handle(t.Context(), RecordsQuery{Q: "rahul", Limit: 5, Holds: func(string) bool { return true }})
	if want := []string{"ok"}; !slices.Equal(kinds(got), want) || !got.Partial {
		t.Fatalf("got %v partial=%v, want %v partial", kinds(got), got.Partial, want)
	}
	if want := []string{"slow", "broken"}; !slices.Equal(failed, want) {
		t.Fatalf("failed = %v, want %v", failed, want)
	}
}
