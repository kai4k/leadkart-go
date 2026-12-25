package tenancy_test

import (
	"context"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

func TestID_IsZero(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		id   tenancy.ID
		want bool
	}{
		{"empty is zero", tenancy.ID(""), true},
		{"non-empty is not zero", tenancy.ID("019df708-f642-7f66-b73b-c7919f2447cb"), false},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.id.IsZero(); got != tc.want {
				t.Fatalf("IsZero() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWithID_FromContext_Roundtrip(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	want := tenancy.ID("019df708-f642-7f66-b73b-c7919f2447cb")
	ctx = tenancy.WithID(ctx, want)

	got, ok := tenancy.FromContext(ctx)
	if !ok {
		t.Fatal("FromContext: ok = false, want true")
	}
	if got != want {
		t.Fatalf("FromContext: got = %q, want %q", got, want)
	}
}

func TestFromContext_AbsentReturnsFalse(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	got, ok := tenancy.FromContext(ctx)
	if ok {
		t.Fatalf("FromContext: ok = true, want false (got id=%q)", got)
	}
	if !got.IsZero() {
		t.Fatalf("FromContext: got = %q, want zero", got)
	}
}

func TestMustFromContext_PanicsWithoutATenant(t *testing.T) {
	t.Parallel()
	for name, ctx := range map[string]context.Context{
		"absent": t.Context(),
		"zero":   tenancy.WithID(t.Context(), tenancy.ID("")),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if r := recover(); r == nil {
					t.Fatal("MustFromContext did not panic")
				}
			}()
			tenancy.MustFromContext(ctx)
		})
	}
}

func TestMustFromContext_ReturnsValueWhenPresent(t *testing.T) {
	t.Parallel()
	want := tenancy.ID("019df708-f642-7f66-b73b-c7919f2447cb")
	ctx := tenancy.WithID(t.Context(), want)
	if got := tenancy.MustFromContext(ctx); got != want {
		t.Fatalf("got = %q, want %q", got, want)
	}
}
